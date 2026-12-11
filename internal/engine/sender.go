package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"lann/internal/discovery"
	"lann/internal/proto"
)

// SendResult describes the outcome of a NOTIFY.
type SendResult struct {
	Target    discovery.Peer
	MsgID     proto.MsgID
	ACK       proto.ACK
	Latency   time.Duration
	Attempts  int
	Acked     bool
	Encrypted bool // always false; kept for forward compatibility in JSON output
}

// SendNotify delivers a notification to exactly one peer and optionally waits
// for an ACK.
//
// TODO(broadcast): a one-to-many variant was deliberately left out of v1
// (decision: P2P only, because peer IPs are known via Tailscale). When needed,
// reuse buildFrame and fan out over the transport's unicast/static peers.
func (e *Engine) SendNotify(ctx context.Context, peer discovery.Peer, title, body, level, tag string, wait bool) (*SendResult, error) {
	n := proto.Notify{
		V:     proto.PayloadVersion,
		Title: title,
		Body:  body,
		Level: level,
		Tag:   tag,
		TS:    e.deps.Clock.Now().UnixMilli(),
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	frame, msgID, err := e.buildFrame(proto.TypeNotify, n)
	if err != nil {
		return nil, err
	}
	res := &SendResult{Target: peer, MsgID: msgID}
	if !peer.Addr.IsValid() {
		return nil, fmt.Errorf("engine: peer %s has no address", peer)
	}
	var ackCh chan proto.ACK
	if wait {
		ackCh = e.registerAck(msgID)
		defer e.unregisterAck(msgID)
	}
	start := time.Now()
	res.Attempts = 1
	if err := e.deps.Transport.SendUnicast(ctx, peer.Addr, frame); err != nil {
		if !wait {
			return res, err
		}
		e.deps.Log.Warn("notify send failed, will retry", "dst", peer.Addr, "err", err)
	}
	if !wait {
		return res, nil
	}
	deadline := start.Add(e.opts.AckWait)
	for attempt := 0; ; attempt++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		waitFor := remaining
		if attempt < len(e.opts.AckRetries) && e.opts.AckRetries[attempt] < waitFor {
			waitFor = e.opts.AckRetries[attempt]
		}
		timer := time.NewTimer(waitFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return res, ctx.Err()
		case ack := <-ackCh:
			timer.Stop()
			res.ACK = ack
			res.Acked = true
			res.Latency = time.Since(start)
			if ack.Status == proto.StatusRejected {
				return res, fmt.Errorf("%w: %s", ErrNotifyFailed, ack.Err)
			}
			return res, nil
		case <-timer.C:
		}
		if attempt < len(e.opts.AckRetries) && time.Now().Before(deadline) {
			res.Attempts++
			if err := e.deps.Transport.SendUnicast(ctx, peer.Addr, frame); err != nil {
				e.deps.Log.Warn("notify retry failed", "dst", peer.Addr, "err", err)
			}
		}
	}
	return res, ErrNoAck
}

func (e *Engine) registerAck(id proto.MsgID) chan proto.ACK {
	ch := make(chan proto.ACK, 1)
	e.ackMu.Lock()
	e.acks[id] = ch
	e.ackMu.Unlock()
	return ch
}

func (e *Engine) unregisterAck(id proto.MsgID) {
	e.ackMu.Lock()
	delete(e.acks, id)
	e.ackMu.Unlock()
}

func (e *Engine) deliverAck(ack proto.ACK) {
	id, err := proto.ParseMsgID(ack.Ref)
	if err != nil {
		return
	}
	e.ackMu.Lock()
	ch, ok := e.acks[id]
	e.ackMu.Unlock()
	if !ok {
		return
	}
	select {
	case ch <- ack:
	default:
	}
}

// parseAddrPort accepts "ip:port" or a bare IP, defaulting the port.
func parseAddrPort(target string, defPort int) (netip.AddrPort, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		host = target
		portStr = ""
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Is4() {
		return netip.AddrPort{}, errors.New("not an ipv4 address")
	}
	port := defPort
	if portStr != "" {
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return netip.AddrPort{}, errors.New("invalid port")
		}
		port = p
	}
	return netip.AddrPortFrom(addr, uint16(port)), nil //nolint:gosec // port range checked
}

// formatPeer is used by CLI output helpers.
func formatPeer(p discovery.Peer) string {
	if strings.TrimSpace(p.Name) == "" {
		return p.Addr.String()
	}
	return fmt.Sprintf("%s (%s)", p.Name, p.Addr)
}
