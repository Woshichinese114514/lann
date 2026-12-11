package discovery

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"

	"lann/internal/clock"
	"lann/internal/proto"
)

type fakeSender struct {
	mu        sync.Mutex
	announce  []netip.AddrPort
	discover  []netip.AddrPort
	broadcast int
}

func (f *fakeSender) SendAnnounce(ctx context.Context, dst netip.AddrPort, broadcast bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if broadcast {
		f.broadcast++
		return nil
	}
	f.announce = append(f.announce, dst)
	return nil
}

func (f *fakeSender) SendDiscover(ctx context.Context, dst netip.AddrPort, broadcast bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if broadcast {
		f.broadcast++
		return nil
	}
	f.discover = append(f.discover, dst)
	return nil
}

func (f *fakeSender) counts() (unicast int, broadcast int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.announce) + len(f.discover), f.broadcast
}

func testID(n byte) proto.SenderID {
	var id proto.SenderID
	id[0] = n
	return id
}

func TestHeartbeatAndProbe(t *testing.T) {
	static := netip.MustParseAddrPort("192.168.1.20:47890")
	m := New(Options{
		Self:          testID(1),
		Name:          "self",
		Heartbeat:     20 * time.Millisecond,
		PeerTTL:       100 * time.Millisecond,
		ProbeCount:    2,
		ProbeInterval: 5 * time.Millisecond,
		StaticPeers:   []netip.AddrPort{static},
		Multicast:     true,
	}, clock.Real{}, testLogger(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeSender{}
	m.Start(ctx, fs)
	time.Sleep(80 * time.Millisecond)
	cancel()
	m.Wait()
	unicast, broadcast := fs.counts()
	if unicast < 2 {
		t.Fatalf("expected unicast announces and probes, got %d", unicast)
	}
	if broadcast < 2 {
		t.Fatalf("expected broadcast frames, got %d", broadcast)
	}
}

func TestObserveAndResolve(t *testing.T) {
	m := New(Options{Self: testID(1), Name: "self", PeerTTL: time.Minute}, clock.Real{}, testLogger(t))
	addr := netip.MustParseAddrPort("10.0.0.5:47890")
	p, isNew := m.Observe(testID(2), proto.Announce{V: 1, Node: "living-room", Port: 47890, Seq: 3}, addr, "eth0")
	if !isNew || p.Name != "living-room" || p.Addr != addr {
		t.Fatalf("unexpected peer: %+v new=%v", p, isNew)
	}
	// Self announces are ignored.
	if _, isNew := m.Observe(testID(1), proto.Announce{Node: "self"}, addr, ""); isNew {
		t.Fatal("self announce stored")
	}
	// Stale sequence keeps old data but refreshes liveness.
	if _, isNew := m.Observe(testID(2), proto.Announce{Node: "old-name", Seq: 2}, addr, ""); isNew {
		t.Fatal("stale announce treated as new")
	}
	if got := m.Peers()[0].Name; got != "living-room" {
		t.Fatalf("stale name overwrote peer: %q", got)
	}
	// New sequence updates.
	m.Observe(testID(2), proto.Announce{Node: "renamed", Seq: 9}, addr, "eth0")
	if got := m.Peers()[0].Name; got != "renamed" {
		t.Fatalf("rename not applied: %q", got)
	}
	if got, err := m.Resolve("renamed"); err != nil || got.Name != "renamed" {
		t.Fatalf("resolve exact: %v %v", got, err)
	}
	if got, err := m.Resolve("ren"); err != nil || got.Name != "renamed" {
		t.Fatalf("resolve prefix: %v %v", got, err)
	}
	if _, err := m.Resolve("nope"); err == nil {
		t.Fatal("missing peer resolved")
	}
	m.Remove(testID(2))
	if len(m.Peers()) != 0 {
		t.Fatal("peer not removed")
	}
}

func TestAmbiguousResolve(t *testing.T) {
	m := New(Options{Self: testID(1), PeerTTL: time.Minute}, clock.Real{}, testLogger(t))
	m.Observe(testID(2), proto.Announce{Node: "phone-1", Seq: 1}, netip.MustParseAddrPort("10.0.0.1:1"), "")
	m.Observe(testID(3), proto.Announce{Node: "phone-2", Seq: 1}, netip.MustParseAddrPort("10.0.0.2:1"), "")
	if _, err := m.Resolve("phone"); err == nil {
		t.Fatal("ambiguous prefix resolved")
	}
	if _, err := m.Resolve("PHONE-1"); err != nil {
		t.Fatalf("case-insensitive resolve: %v", err)
	}
}

func TestSweepExpiresDynamicPeers(t *testing.T) {
	m := New(Options{Self: testID(1), PeerTTL: time.Nanosecond}, clock.Real{}, testLogger(t))
	m.Observe(testID(2), proto.Announce{Node: "gone", Seq: 1}, netip.MustParseAddrPort("10.0.0.9:1"), "")
	time.Sleep(2 * time.Millisecond)
	m.Sweep()
	if len(m.Peers()) != 0 {
		t.Fatalf("expired peer kept: %+v", m.Peers())
	}
}

func TestStaticTracking(t *testing.T) {
	addr := netip.MustParseAddrPort("192.168.1.30:47890")
	m := New(Options{Self: testID(1), PeerTTL: time.Minute, StaticPeers: []netip.AddrPort{addr}}, clock.Real{}, testLogger(t))
	if st := m.Statics(); len(st) != 1 || st[0].Seen {
		t.Fatalf("initial static state: %+v", st)
	}
	m.Observe(testID(5), proto.Announce{Node: "static-node", Seq: 1}, addr, "")
	st := m.Statics()
	if !st[0].Seen {
		t.Fatalf("static not marked seen: %+v", st)
	}
	peers := m.Peers()
	if len(peers) != 1 || !peers[0].Static || peers[0].Source != SourceStatic {
		t.Fatalf("static peer flags: %+v", peers)
	}
	time.Sleep(2 * time.Millisecond)
	m.opts.PeerTTL = time.Nanosecond
	m.Sweep()
	if len(m.Peers()) != 1 {
		t.Fatal("static peer should never expire")
	}
	if m.Statics()[0].Seen {
		t.Fatal("silent static peer still marked seen")
	}
}
