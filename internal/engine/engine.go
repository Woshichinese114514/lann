// Package engine wires transport, discovery, security and notifications into the
// listen/send/discover behaviours.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"lann/internal/clock"
	"lann/internal/discovery"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/security"
	"lann/internal/transport"
)

// Sentinel errors.
var (
	ErrNoAck             = errors.New("engine: no ack received")
	ErrBadSignature      = errors.New("engine: invalid signature")
	ErrUnsigned          = errors.New("engine: unsigned frame rejected")
	ErrMulticastDisabled = errors.New("engine: multicast is disabled")
	ErrTooLarge          = errors.New("engine: message too large")
	ErrNotifyFailed      = errors.New("engine: notification delivery failed")
	ErrNotReady          = errors.New("engine: local node identity missing")
)

// Deps are the injected collaborators.
type Deps struct {
	Transport transport.Transport
	Codec     proto.Codec
	Signer    security.Signer
	Notifier  notifier.Notifier
	Clock     clock.Clock
	Log       *slog.Logger
}

// Options is the engine configuration.
type Options struct {
	SenderID       proto.SenderID
	NodeName       string
	ListenPort     int
	Multicast      bool
	RequireSign    bool
	DedupeTTL      time.Duration
	ReplayWindow   time.Duration
	Heartbeat      time.Duration
	PeerTTL        time.Duration
	ProbeCount     int
	ProbeInterval  time.Duration
	StaticPeers    []netip.AddrPort
	AckWait        time.Duration
	AckRetries     []time.Duration
	MinLevel       string
	MaxFrame       int
	RatePerSender  float64
	RateBurst      int
}

// DefaultAckRetries is the retransmission schedule for unacknowledged NOTIFYs.
var DefaultAckRetries = []time.Duration{300 * time.Millisecond, 900 * time.Millisecond, 2100 * time.Millisecond}

// Handlers receive engine events.
type Handlers struct {
	OnNotify func(proto.Notify, discovery.Peer)
	OnPeer   func(discovery.Peer)
}

// Engine coordinates one lann node.
type Engine struct {
	deps    Deps
	opts    Options
	manager *discovery.Manager
	dedupe  *security.Deduper
	replay  *security.ReplayGuard
	limiter *security.Limiter

	ackMu sync.Mutex
	acks  map[proto.MsgID]chan proto.ACK
}

// New builds an engine, applying defaults for zero values.
func New(deps Deps, opts Options) *Engine {
	if deps.Codec == nil {
		deps.Codec = proto.JSONCodec{}
	}
	if deps.Clock == nil {
		deps.Clock = clock.Real{}
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	if opts.AckWait <= 0 {
		opts.AckWait = 5 * time.Second
	}
	if len(opts.AckRetries) == 0 {
		opts.AckRetries = DefaultAckRetries
	}
	if opts.MinLevel == "" {
		opts.MinLevel = "info"
	}
	if opts.MaxFrame <= 0 {
		opts.MaxFrame = proto.MaxFrame
	}
	if opts.DedupeTTL <= 0 {
		opts.DedupeTTL = 10 * time.Minute
	}
	if opts.ReplayWindow <= 0 {
		opts.ReplayWindow = 5 * time.Minute
	}
	if opts.RatePerSender <= 0 {
		opts.RatePerSender = 32
	}
	if opts.RateBurst <= 0 {
		opts.RateBurst = 64
	}
	e := &Engine{
		deps:    deps,
		opts:    opts,
		dedupe:  security.NewDeduper(opts.DedupeTTL, 4096, deps.Clock.Now),
		replay:  security.NewReplayGuard(opts.ReplayWindow, deps.Clock.Now),
		limiter: security.NewLimiter(opts.RatePerSender, float64(opts.RateBurst), deps.Clock.Now),
		acks:    map[proto.MsgID]chan proto.ACK{},
	}
	e.manager = discovery.New(discovery.Options{
		Self:          opts.SenderID,
		Name:          opts.NodeName,
		Heartbeat:     opts.Heartbeat,
		PeerTTL:       opts.PeerTTL,
		ProbeCount:    opts.ProbeCount,
		ProbeInterval: opts.ProbeInterval,
		StaticPeers:   opts.StaticPeers,
		Multicast:     opts.Multicast,
	}, deps.Clock, deps.Log)
	return e
}

// Manager exposes the peer table.
func (e *Engine) Manager() *discovery.Manager { return e.manager }

// Transport exposes the transport (for doctor output).
func (e *Engine) Transport() transport.Transport { return e.deps.Transport }

// Listen runs the receive loop until ctx is cancelled or count notifications
// have been delivered (count <= 0 means forever).
func (e *Engine) Listen(ctx context.Context, count int) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var delivered int
	var mu sync.Mutex
	h := Handlers{
		OnNotify: func(n proto.Notify, p discovery.Peer) {
			mu.Lock()
			delivered++
			done := count > 0 && delivered >= count
			mu.Unlock()
			if done {
				cancel()
			}
		},
	}
	err := e.Run(runCtx, h)
	if err != nil {
		return err
	}
	if count > 0 {
		mu.Lock()
		got := delivered
		mu.Unlock()
		if got < count {
			return fmt.Errorf("engine: listener stopped after %d/%d notifications", got, count)
		}
	}
	return nil
}

// Run starts discovery and processes frames until ctx is cancelled.
func (e *Engine) Run(ctx context.Context, h Handlers) error {
	e.manager.Start(ctx, e)
	for {
		pkt, err := e.deps.Transport.Recv(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
		e.handlePacket(ctx, pkt, h)
	}
}

// Runner is a background receive loop started by Start.
type Runner struct {
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	err    error
}

// Start launches the receive loop (and discovery) in the background.
func (e *Engine) Start(ctx context.Context) *Runner {
	rctx, cancel := context.WithCancel(ctx)
	r := &Runner{cancel: cancel, done: make(chan struct{})}
	go func() {
		err := e.Run(rctx, Handlers{})
		r.mu.Lock()
		r.err = err
		r.mu.Unlock()
		close(r.done)
	}()
	return r
}

// Stop cancels the loop and waits for it to exit.
func (r *Runner) Stop() {
	r.cancel()
	<-r.done
}

// Err reports the loop error, if any.
func (r *Runner) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// Discover listens for timeout and returns the peers learned meanwhile.
func (e *Engine) Discover(ctx context.Context, timeout time.Duration) ([]discovery.Peer, error) {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := e.Run(dctx, Handlers{}); err != nil {
		return nil, err
	}
	return e.manager.Peers(), nil
}

func (e *Engine) handlePacket(ctx context.Context, pkt transport.Packet, h Handlers) {
	frame, err := proto.Decode(pkt.Data, e.opts.MaxFrame)
	if err != nil {
		e.deps.Log.Debug("drop malformed frame", "src", pkt.Src, "err", err)
		return
	}
	if frame.Header.SenderID == e.opts.SenderID {
		return // our own multicast echo
	}
	if err := e.verify(frame); err != nil {
		e.deps.Log.Debug("drop unauthenticated frame", "src", pkt.Src, "type", frame.Header.Type.String(), "err", err)
		return
	}
	ts := time.UnixMilli(frame.Header.Timestamp)
	if err := e.replay.Check(ts); err != nil {
		e.deps.Log.Debug("drop replayed frame", "src", pkt.Src, "type", frame.Header.Type.String(), "err", err)
		return
	}
	if !e.limiter.Allow(frame.Header.SenderID) {
		e.deps.Log.Debug("drop rate-limited frame", "src", pkt.Src, "type", frame.Header.Type.String())
		return
	}
	switch frame.Header.Type {
	case proto.TypeNotify:
		e.handleNotify(ctx, frame, pkt, h)
	case proto.TypeAnnounce:
		var a proto.Announce
		if err := e.deps.Codec.Decode(frame.Payload, &a); err != nil {
			e.deps.Log.Debug("bad announce payload", "src", pkt.Src, "err", err)
			return
		}
		if err := a.Validate(); err != nil {
			e.deps.Log.Debug("invalid announce payload", "src", pkt.Src, "err", err)
			return
		}
		peer, isNew := e.manager.Observe(frame.Header.SenderID, a, pkt.Src, pkt.IfaceName)
		if isNew && h.OnPeer != nil {
			h.OnPeer(peer)
		}
	case proto.TypeDiscover:
		var d proto.Discover
		if err := e.deps.Codec.Decode(frame.Payload, &d); err != nil {
			e.deps.Log.Debug("bad discover payload", "src", pkt.Src, "err", err)
			return
		}
		e.manager.TouchStatic(pkt.Src)
		if err := e.SendAnnounce(ctx, pkt.Src, false); err != nil {
			e.deps.Log.Debug("announce reply failed", "dst", pkt.Src, "err", err)
		}
	case proto.TypeACK:
		var ack proto.ACK
		if err := e.deps.Codec.Decode(frame.Payload, &ack); err != nil {
			e.deps.Log.Debug("bad ack payload", "src", pkt.Src, "err", err)
			return
		}
		if err := ack.Validate(); err != nil {
			e.deps.Log.Debug("invalid ack payload", "src", pkt.Src, "err", err)
			return
		}
		e.deliverAck(ack)
	case proto.TypeBye:
		e.manager.Remove(frame.Header.SenderID)
	default:
		e.deps.Log.Debug("drop unknown frame type", "type", frame.Header.Type)
	}
}

func (e *Engine) handleNotify(ctx context.Context, frame *proto.Frame, pkt transport.Packet, h Handlers) {
	var n proto.Notify
	if err := e.deps.Codec.Decode(frame.Payload, &n); err != nil {
		e.deps.Log.Debug("bad notify payload", "src", pkt.Src, "err", err)
		return
	}
	if err := n.Validate(); err != nil {
		e.deps.Log.Debug("invalid notify payload", "src", pkt.Src, "err", err)
		return
	}
	if dup := e.dedupe.SeenOrMark(frame.Header.SenderID, frame.Header.MsgID); dup {
		e.deps.Log.Debug("duplicate notify", "src", pkt.Src, "msg", frame.Header.MsgID.Hex())
		e.sendAck(ctx, pkt.Src, frame.Header.MsgID, proto.StatusDup, "")
		return
	}
	sender := e.peerFor(frame.Header.SenderID, pkt.Src)
	note := notifier.Notification{
		Title:  n.Title,
		Body:   n.Body,
		Level:  n.Level,
		Tag:    n.Tag,
		Sender: sender.Name,
		At:     time.UnixMilli(frame.Header.Timestamp),
	}
	var deliverErr error
	if notifier.LevelAllowed(e.opts.MinLevel, n.Level) {
		nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		deliverErr = e.deps.Notifier.Notify(nctx, note)
		cancel()
	} else {
		e.deps.Log.Debug("notification filtered by min_level", "level", n.Level, "min", e.opts.MinLevel)
	}
	if deliverErr != nil {
		e.deps.Log.Warn("notification delivery failed", "from", note.Sender, "title", note.Title, "err", deliverErr)
		e.sendAck(ctx, pkt.Src, frame.Header.MsgID, proto.StatusRejected, deliverErr.Error())
	} else {
		e.deps.Log.Info("notification", "from", note.Sender, "src", pkt.Src, "level", note.Level, "title", note.Title, "body", note.Body)
		e.sendAck(ctx, pkt.Src, frame.Header.MsgID, proto.StatusOK, "")
	}
	if h.OnNotify != nil {
		h.OnNotify(n, sender)
	}
}

func (e *Engine) peerFor(id proto.SenderID, addr netip.AddrPort) discovery.Peer {
	for _, p := range e.manager.Peers() {
		if p.SenderID == id {
			return p
		}
	}
	return discovery.Peer{SenderID: id, Addr: addr, Name: id.Hex()}
}

func (e *Engine) verify(frame *proto.Frame) error {
	if !e.opts.RequireSign {
		return nil // security off: accept regardless of tag
	}
	if !frame.Header.Signed() {
		return ErrUnsigned
	}
	header, err := frame.HeaderBytes()
	if err != nil {
		return err
	}
	if e.deps.Signer == nil || !e.deps.Signer.Enabled() {
		return ErrBadSignature
	}
	if !e.deps.Signer.Verify(header, frame.Payload, frame.Tag) {
		return ErrBadSignature
	}
	return nil
}

// buildFrame encodes payload, adds identity/timestamp and signs when required.
func (e *Engine) buildFrame(t proto.MsgType, payload any) ([]byte, proto.MsgID, error) {
	id, err := proto.NewMsgID()
	if err != nil {
		return nil, id, err
	}
	body, err := e.deps.Codec.Encode(payload)
	if err != nil {
		return nil, id, err
	}
	f := &proto.Frame{
		Header: proto.Header{
			Type:       t,
			MsgID:      id,
			SenderID:   e.opts.SenderID,
			Timestamp:  e.deps.Clock.Now().UnixMilli(),
			PayloadLen: uint32(len(body)), //nolint:gosec // bounded by MaxFrame
		},
		Payload: body,
	}
	if e.opts.RequireSign && e.deps.Signer != nil && e.deps.Signer.Enabled() {
		f.Header.Flags |= proto.FlagHMAC
		header, err := f.HeaderBytes()
		if err != nil {
			return nil, id, err
		}
		f.Tag = e.deps.Signer.Sign(header, body)
	}
	b, err := f.Marshal()
	if err != nil {
		if errors.Is(err, proto.ErrTooLarge) {
			return nil, id, fmt.Errorf("%w: %d bytes (max %d, trim the title/body)", ErrTooLarge, len(body), proto.MaxPayload)
		}
		return nil, id, err
	}
	return b, id, nil
}

// SendAnnounce sends an ANNOUNCE frame, broadcast or unicast.
func (e *Engine) SendAnnounce(ctx context.Context, dst netip.AddrPort, broadcast bool) error {
	a := proto.Announce{
		V:    proto.PayloadVersion,
		Node: e.opts.NodeName,
		Port: e.opts.ListenPort,
		Caps: []string{"notify"},
		Seq:  e.manager.NextSeq(),
	}
	frame, _, err := e.buildFrame(proto.TypeAnnounce, a)
	if err != nil {
		return err
	}
	if broadcast {
		if !e.opts.Multicast {
			return nil
		}
		_, err := e.deps.Transport.SendMulticast(ctx, frame)
		return err
	}
	return e.deps.Transport.SendUnicast(ctx, dst, frame)
}

// SendDiscover sends a DISCOVER frame, broadcast or unicast.
func (e *Engine) SendDiscover(ctx context.Context, dst netip.AddrPort, broadcast bool) error {
	nonce, err := proto.NewMsgID()
	if err != nil {
		return err
	}
	d := proto.Discover{V: proto.PayloadVersion, Nonce: nonce.Hex()}
	frame, _, err := e.buildFrame(proto.TypeDiscover, d)
	if err != nil {
		return err
	}
	if broadcast {
		if !e.opts.Multicast {
			return nil
		}
		_, err := e.deps.Transport.SendMulticast(ctx, frame)
		return err
	}
	return e.deps.Transport.SendUnicast(ctx, dst, frame)
}

func (e *Engine) sendAck(ctx context.Context, dst netip.AddrPort, ref proto.MsgID, status, errMsg string) {
	payload := proto.ACK{V: proto.PayloadVersion, Ref: ref.Hex(), Status: status, Err: errMsg}
	frame, _, err := e.buildFrame(proto.TypeACK, payload)
	if err != nil {
		e.deps.Log.Debug("build ack failed", "err", err)
		return
	}
	if err := e.deps.Transport.SendUnicast(ctx, dst, frame); err != nil {
		e.deps.Log.Debug("send ack failed", "dst", dst, "err", err)
	}
}

// SendBye tells peers this node is leaving.
func (e *Engine) SendBye(ctx context.Context) error {
	payload := proto.Bye{V: proto.PayloadVersion, Node: e.opts.NodeName}
	frame, _, err := e.buildFrame(proto.TypeBye, payload)
	if err != nil {
		return err
	}
	if e.opts.Multicast {
		if _, err := e.deps.Transport.SendMulticast(ctx, frame); err == nil {
			return nil
		}
	}
	for _, addr := range e.opts.StaticPeers {
		if err := e.deps.Transport.SendUnicast(ctx, addr, frame); err != nil {
			e.deps.Log.Debug("bye to static peer failed", "addr", addr, "err", err)
		}
	}
	return nil
}

// Peers returns the current peer table.
func (e *Engine) Peers() []discovery.Peer { return e.manager.Peers() }

// Statics returns static peer reachability.
func (e *Engine) Statics() []discovery.StaticPeer { return e.manager.Statics() }

// ResolvePeer turns a name or host:port target into a peer. Names are looked up
// in the current table; addresses are used directly.
func (e *Engine) ResolvePeer(target string) (discovery.Peer, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return discovery.Peer{}, errors.New("engine: empty target")
	}
	if ap, err := parseAddrPort(target, e.opts.ListenPort); err == nil {
		return discovery.Peer{Name: ap.String(), Addr: ap}, nil
	}
	return e.manager.Resolve(target)
}
