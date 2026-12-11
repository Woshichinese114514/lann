package engine

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"lann/internal/clock"
	"lann/internal/discovery"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/security"
	"lann/internal/transport"
)

type mockTransport struct {
	mu        sync.Mutex
	sent      []sentFrame
	sentCh    chan []byte
	recvCh    chan transport.Packet
	ifaces    []transport.IfaceInfo
	multicast bool
	sendErr   error
}

type sentFrame struct {
	dst   netip.AddrPort
	frame []byte
}

func newMockTransport() *mockTransport {
	return &mockTransport{
		sentCh: make(chan []byte, 64),
		recvCh: make(chan transport.Packet, 64),
		ifaces: []transport.IfaceInfo{{Name: "eth0", Index: 1, IPv4: netip.MustParseAddr("10.0.0.1"), Up: true, Multicast: true}},
		multicast: true,
	}
}

func (m *mockTransport) SendUnicast(ctx context.Context, dst netip.AddrPort, frame []byte) error {
	if m.sendErr != nil {
		return m.sendErr
	}
	m.mu.Lock()
	m.sent = append(m.sent, sentFrame{dst: dst, frame: append([]byte(nil), frame...)})
	m.mu.Unlock()
	select {
	case m.sentCh <- append([]byte(nil), frame...):
	default:
	}
	return nil
}

func (m *mockTransport) SendMulticast(ctx context.Context, frame []byte) (int, error) {
	return 1, nil
}

func (m *mockTransport) Recv(ctx context.Context) (transport.Packet, error) {
	select {
	case p := <-m.recvCh:
		return p, nil
	case <-ctx.Done():
		return transport.Packet{}, ctx.Err()
	}
}

func (m *mockTransport) Interfaces() []transport.IfaceInfo { return m.ifaces }
func (m *mockTransport) MulticastEnabled() bool           { return m.multicast }
func (m *mockTransport) Close() error                     { return nil }

func (m *mockTransport) sentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func (m *mockTransport) sentSnapshot() []sentFrame {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sentFrame, len(m.sent))
	copy(out, m.sent)
	return out
}

type countingNotifier struct {
	mu    sync.Mutex
	count int
	last  notifier.Notification
	err   error
}

func (c *countingNotifier) Notify(ctx context.Context, n notifier.Notification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
	c.last = n
	return c.err
}

func (c *countingNotifier) Name() string { return "counting" }

func (c *countingNotifier) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

func testLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

func testID(n byte) proto.SenderID {
	var id proto.SenderID
	id[0] = n
	return id
}

func buildFrame(t *testing.T, sender proto.SenderID, typ proto.MsgType, payload any, signer security.Signer) ([]byte, proto.MsgID) {
	t.Helper()
	id, err := proto.NewMsgID()
	if err != nil {
		t.Fatal(err)
	}
	body, err := (proto.JSONCodec{}).Encode(payload)
	if err != nil {
		t.Fatal(err)
	}
	f := &proto.Frame{
		Header: proto.Header{
			Type:      typ,
			MsgID:     id,
			SenderID:  sender,
			Timestamp: time.Now().UnixMilli(),
			PayloadLen: uint32(len(body)),
		},
		Payload: body,
	}
	if signer != nil {
		f.Header.Flags |= proto.FlagHMAC
		header, err := f.HeaderBytes()
		if err != nil {
			t.Fatal(err)
		}
		f.Tag = signer.Sign(header, body)
	}
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b, id
}

func newTestEngine(t *testing.T, tr transport.Transport, n notifier.Notifier, opts Options) *Engine {
	t.Helper()
	if opts.SenderID == (proto.SenderID{}) {
		opts.SenderID = testID(1)
	}
	if opts.NodeName == "" {
		opts.NodeName = "test"
	}
	if opts.MaxFrame == 0 {
		opts.MaxFrame = proto.MaxFrame
	}
	if opts.Heartbeat == 0 {
		opts.Heartbeat = time.Minute
	}
	if opts.PeerTTL == 0 {
		opts.PeerTTL = time.Minute
	}
	if opts.ProbeCount == 0 {
		opts.ProbeCount = 1
	}
	if opts.ProbeInterval == 0 {
		opts.ProbeInterval = time.Hour
	}
	return New(Deps{
		Transport: tr,
		Codec:     proto.JSONCodec{},
		Signer:    optsSigner(opts),
		Notifier:  n,
		Clock:     clock.Real{},
		Log:       testLog(),
	}, opts)
}

func optsSigner(opts Options) security.Signer {
	if opts.RequireSign {
		return security.NewHMACSigner([]byte("0123456789abcdef0123456789abcdef"))
	}
	return nil
}

func TestNotifyDedupesButReacks(t *testing.T) {
	tr := newMockTransport()
	n := &countingNotifier{}
	e := newTestEngine(t, tr, n, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.Run(ctx, Handlers{}) }()

	frame, _ := buildFrame(t, testID(2), proto.TypeNotify, proto.Notify{V: 1, Title: "hello", Body: "world"}, nil)
	for i := 0; i < 2; i++ {
		tr.recvCh <- transport.Packet{Data: frame, Src: netip.MustParseAddrPort("10.0.0.2:47890")}
	}
	deadline := time.Now().Add(2 * time.Second)
	for n.calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := n.calls(); got != 1 {
		t.Fatalf("notifier calls = %d, want 1 (duplicate should be acked, not re-notified)", got)
	}
	acks := 0
	for _, s := range tr.sentSnapshot() {
		f, err := proto.Decode(s.frame, 0)
		if err == nil && f.Header.Type == proto.TypeACK {
			acks++
		}
	}
	if acks != 2 {
		t.Fatalf("acks = %d, want 2 (ok + dup)", acks)
	}
}

func TestBadSignatureRejected(t *testing.T) {
	tr := newMockTransport()
	n := &countingNotifier{}
	e := newTestEngine(t, tr, n, Options{RequireSign: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.Run(ctx, Handlers{}) }()

	wrong := security.NewHMACSigner([]byte("ffffffffffffffffffffffffffffffff"))
	frame, _ := buildFrame(t, testID(2), proto.TypeNotify, proto.Notify{V: 1, Title: "evil"}, wrong)
	tr.recvCh <- transport.Packet{Data: frame, Src: netip.MustParseAddrPort("10.0.0.2:47890")}
	time.Sleep(150 * time.Millisecond)
	if n.calls() != 0 {
		t.Fatalf("notifier called %d times for bad signature", n.calls())
	}
	for _, s := range tr.sentSnapshot() {
		if f, err := proto.Decode(s.frame, 0); err == nil && f.Header.Type == proto.TypeACK {
			t.Fatal("rejected frame must not be acked")
		}
	}
}

func TestReplayWindowRejected(t *testing.T) {
	tr := newMockTransport()
	n := &countingNotifier{}
	e := newTestEngine(t, tr, n, Options{ReplayWindow: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.Run(ctx, Handlers{}) }()

	id, _ := proto.NewMsgID()
	body, _ := (proto.JSONCodec{}).Encode(proto.Notify{V: 1, Title: "old"})
	f := &proto.Frame{Header: proto.Header{Type: proto.TypeNotify, MsgID: id, SenderID: testID(2), Timestamp: time.Now().Add(-time.Hour).UnixMilli(), PayloadLen: uint32(len(body))}, Payload: body}
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	tr.recvCh <- transport.Packet{Data: b, Src: netip.MustParseAddrPort("10.0.0.2:47890")}
	time.Sleep(150 * time.Millisecond)
	if n.calls() != 0 {
		t.Fatalf("stale frame delivered %d times", n.calls())
	}
}

func TestSendNotifyAcked(t *testing.T) {
	tr := newMockTransport()
	e := newTestEngine(t, tr, &countingNotifier{}, Options{AckWait: time.Second, AckRetries: []time.Duration{50 * time.Millisecond}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := e.Start(ctx)
	defer r.Stop()

	peer := discovery.Peer{SenderID: testID(2), Name: "target", Addr: netip.MustParseAddrPort("10.0.0.2:47890")}
	go func() {
		select {
		case raw := <-tr.sentCh:
			f, err := proto.Decode(raw, 0)
			if err != nil || f.Header.Type != proto.TypeNotify {
				return
			}
			ackPayload := proto.ACK{V: 1, Ref: f.Header.MsgID.Hex(), Status: proto.StatusOK}
			body, _ := (proto.JSONCodec{}).Encode(ackPayload)
			ackID, _ := proto.NewMsgID()
			af := &proto.Frame{Header: proto.Header{Type: proto.TypeACK, MsgID: ackID, SenderID: testID(2), Timestamp: time.Now().UnixMilli(), PayloadLen: uint32(len(body))}, Payload: body}
			ab, _ := af.Marshal()
			tr.recvCh <- transport.Packet{Data: ab, Src: netip.MustParseAddrPort("10.0.0.2:47890")}
		case <-time.After(2 * time.Second):
		}
	}()
	res, err := e.SendNotify(ctx, peer, "title", "body", "info", "", true)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if !res.Acked || res.ACK.Status != proto.StatusOK {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestSendNotifyNoAck(t *testing.T) {
	tr := newMockTransport()
	e := newTestEngine(t, tr, &countingNotifier{}, Options{AckWait: 80 * time.Millisecond, AckRetries: []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := e.Start(ctx)
	defer r.Stop()
	peer := discovery.Peer{SenderID: testID(2), Name: "target", Addr: netip.MustParseAddrPort("10.0.0.2:47890")}
	_, err := e.SendNotify(ctx, peer, "title", "", "info", "", true)
	if !errors.Is(err, ErrNoAck) {
		t.Fatalf("err = %v, want ErrNoAck", err)
	}
	if got := tr.sentCount(); got != 3 {
		t.Fatalf("send attempts = %d, want 3", got)
	}
	// A fire-and-forget send returns immediately without waiting.
	res, err := e.SendNotify(ctx, peer, "t", "b", "info", "", false)
	if err != nil || res.Acked {
		t.Fatalf("fire and forget: %+v %v", res, err)
	}
}

func TestSendNotifyTooLarge(t *testing.T) {
	tr := newMockTransport()
	e := newTestEngine(t, tr, &countingNotifier{}, Options{})
	huge := strings.Repeat("x", proto.MaxPayload+10)
	if _, err := e.SendNotify(context.Background(), discovery.Peer{Addr: netip.MustParseAddrPort("10.0.0.2:47890")}, "t", huge, "info", "", false); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestResolvePeer(t *testing.T) {
	tr := newMockTransport()
	e := newTestEngine(t, tr, &countingNotifier{}, Options{})
	if p, err := e.ResolvePeer("10.0.0.9:1234"); err != nil || p.Addr.Port() != 1234 {
		t.Fatalf("direct addr: %+v %v", p, err)
	}
	e.manager.Observe(testID(3), proto.Announce{Node: "laptop", Seq: 1}, netip.MustParseAddrPort("10.0.0.3:47890"), "")
	if p, err := e.ResolvePeer("laptop"); err != nil || p.Name != "laptop" {
		t.Fatalf("name resolve: %+v %v", p, err)
	}
	if _, err := e.ResolvePeer("nope"); err == nil {
		t.Fatal("unknown name resolved")
	}
}
