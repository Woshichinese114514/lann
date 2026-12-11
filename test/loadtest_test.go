//go:build integration

// Package integration also contains a light loopback load test.
package integration

import (
	"context"
	"log/slog"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lann/internal/clock"
	"lann/internal/discovery"
	"lann/internal/engine"
	"lann/internal/notifier"
	"lann/internal/proto"
)

type countingRecorder struct {
	n atomic.Int64
}

func (c *countingRecorder) Notify(ctx context.Context, n notifier.Notification) error {
	c.n.Add(1)
	return nil
}

func (c *countingRecorder) Name() string { return "counter" }

func loadCount() int {
	if v := os.Getenv("LANN_LOAD_N"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 300
}

// TestLoadLoopback measures ACK latency for N sequential sends and delivery of
// a fire-and-forget burst over real loopback UDP. Rate limiting is raised so the
// transport path is what gets measured.
func TestLoadLoopback(t *testing.T) {
	n := loadCount()
	log := slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError}))
	trA := openTransport(t, 0, true)
	trB := openTransport(t, 0, true)
	rec := &countingRecorder{}

	var idA, idB proto.SenderID
	idA[0], idB[0] = 0xA1, 0xB2
	base := engine.Options{
		ListenPort:    0,
		Heartbeat:     time.Minute,
		PeerTTL:       time.Minute,
		ProbeCount:    0,
		ProbeInterval: time.Hour,
		DedupeTTL:     10 * time.Minute,
		ReplayWindow:  5 * time.Minute,
		MinLevel:      "info",
		RatePerSender: 5000,
		RateBurst:     5000,
	}
	optsA := base
	optsA.SenderID, optsA.NodeName, optsA.ListenPort = idA, "listener", trA.Port()
	optsB := base
	optsB.SenderID, optsB.NodeName, optsB.ListenPort = idB, "sender", trB.Port()
	optsB.AckWait = 2 * time.Second
	optsB.AckRetries = []time.Duration{50 * time.Millisecond}

	engA := engine.New(engine.Deps{Transport: trA, Notifier: rec, Clock: clock.Real{}, Log: log}, optsA)
	engB := engine.New(engine.Deps{Transport: trB, Notifier: notifier.NewLog(log), Clock: clock.Real{}, Log: log}, optsB)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = engA.Run(ctx, engine.Handlers{}) }()
	runner := engB.Start(ctx)
	defer runner.Stop()

	peer := discovery.Peer{SenderID: idB, Name: "listener", Addr: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(trA.Port()))}

	// Sequential, ACKed sends.
	lat := make([]time.Duration, 0, n)
	var acked int
	start := time.Now()
	for i := 0; i < n; i++ {
		res, err := engB.SendNotify(ctx, peer, "load", "seq", "info", "", true)
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		if res.Acked && res.ACK.Status == proto.StatusOK {
			acked++
			lat = append(lat, res.Latency)
		}
	}
	seqElapsed := time.Since(start)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	pct := func(p float64) time.Duration {
		if len(lat) == 0 {
			return 0
		}
		return lat[int(float64(len(lat)-1)*p)]
	}
	t.Logf("ack load: n=%d acked=%d elapsed=%s rate=%.0f/s p50=%s p95=%s p99=%s max=%s",
		n, acked, seqElapsed.Round(time.Millisecond), float64(n)/seqElapsed.Seconds(),
		pct(0.50).Round(time.Microsecond), pct(0.95).Round(time.Microsecond),
		pct(0.99).Round(time.Microsecond), lat[len(lat)-1].Round(time.Microsecond))
	if acked != n {
		t.Fatalf("acked %d/%d sequential sends", acked, n)
	}

	// Fire-and-forget burst: measure delivery, not ACKs.
	before := rec.n.Load()
	burstStart := time.Now()
	sent := 0
	for i := 0; i < n; i++ {
		if _, err := engB.SendNotify(ctx, peer, "load", "burst", "info", "", false); err != nil {
			t.Fatalf("burst send %d: %v", i, err)
		}
		sent++
	}
	burstSend := time.Since(burstStart)
	deadline := time.Now().Add(3 * time.Second)
	for rec.n.Load()-before < int64(sent) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	delivered := rec.n.Load() - before
	t.Logf("burst: sent=%d delivered=%d (%.1f%%) send_time=%s",
		sent, delivered, float64(delivered)*100/float64(sent), burstSend.Round(time.Millisecond))
	// Fire-and-forget is UDP: kernel drops are expected under burst. Treat the
	// delivery rate as a report, only failing on a catastrophic regression.
	if delivered < int64(sent)/2 {
		t.Fatalf("burst delivered only %d/%d", delivered, sent)
	}

	// Duplicate handling is covered by internal/engine tests; here we only
	// measure transport + delivery throughput.
	t.Logf("ok")
}
