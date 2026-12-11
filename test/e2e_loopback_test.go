//go:build integration

// Package integration exercises two engines over real UDP sockets on loopback.
package integration

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"lann/internal/clock"
	"lann/internal/discovery"
	"lann/internal/engine"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/transport"
)

type recorder struct {
	ch chan notifier.Notification
}

func (r *recorder) Notify(ctx context.Context, n notifier.Notification) error {
	select {
	case r.ch <- n:
	default:
	}
	return nil
}

func (r *recorder) Name() string { return "recorder" }

func openTransport(t *testing.T, mcastPort int, disable bool) *transport.UDPTransport {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := transport.Open(ctx, transport.Options{
		Port:             0,
		MulticastPort:    mcastPort,
		Group:            netip.MustParseAddr("239.255.42.99"),
		MaxFrame:         proto.MaxFrame,
		Interfaces:       []string{"lo"},
		MulticastTTL:     1,
		DisableMulticast: disable,
	}, slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError})))
	if err != nil {
		t.Skipf("cannot open loopback transport: %v", err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

func TestE2EUnicast(t *testing.T) {
	log := slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError}))
	trA := openTransport(t, 0, true)
	trB := openTransport(t, 0, true)
	rec := &recorder{ch: make(chan notifier.Notification, 4)}

	var idA, idB proto.SenderID
	idA[0], idB[0] = 0xA1, 0xB2
	listenAddr := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(trA.Port()))

	engA := engine.New(engine.Deps{Transport: trA, Notifier: rec, Clock: clock.Real{}, Log: log}, engine.Options{
		SenderID: idA, NodeName: "listener", ListenPort: trA.Port(),
		Heartbeat: time.Minute, PeerTTL: time.Minute, ProbeCount: 1, ProbeInterval: time.Hour,
		DedupeTTL: 10 * time.Minute, ReplayWindow: 5 * time.Minute, MinLevel: "info",
	})
	engB := engine.New(engine.Deps{Transport: trB, Notifier: notifier.NewLog(log), Clock: clock.Real{}, Log: log}, engine.Options{
		SenderID: idB, NodeName: "sender", ListenPort: trB.Port(),
		Heartbeat: time.Minute, PeerTTL: time.Minute, ProbeCount: 1, ProbeInterval: time.Hour,
		DedupeTTL: 10 * time.Minute, ReplayWindow: 5 * time.Minute, MinLevel: "info",
		AckWait: 2 * time.Second, AckRetries: []time.Duration{200 * time.Millisecond},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = engA.Run(ctx, engine.Handlers{}) }()
	runner := engB.Start(ctx)
	defer runner.Stop()

	peer := discovery.Peer{SenderID: idB, Name: "listener", Addr: listenAddr}
	res, err := engB.SendNotify(ctx, peer, "e2e", "hello", "info", "", true)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if !res.Acked || res.ACK.Status != proto.StatusOK {
		t.Fatalf("unexpected ack: %+v", res)
	}
	select {
	case n := <-rec.ch:
		if n.Title != "e2e" || n.Body != "hello" {
			t.Fatalf("unexpected notification: %+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not deliver the notification")
	}
}
