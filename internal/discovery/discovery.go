// Package discovery maintains the peer table from multicast announcements,
// unicast heartbeats and the static peer list.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lann/internal/clock"
	"lann/internal/proto"
)

// Source describes how a peer was learned.
type Source string

const (
	SourceMulticast Source = "multicast"
	SourceStatic    Source = "static"
	SourceDirect    Source = "direct"
)

// Peer is one known remote node.
type Peer struct {
	SenderID proto.SenderID
	Name     string
	Addr     netip.AddrPort
	Source   Source
	Static   bool
	LastSeen time.Time
	Seq      int64
	Iface    string
}

// StaticPeer reports reachability of a configured static address.
type StaticPeer struct {
	Addr     netip.AddrPort
	LastSeen time.Time
	Seen     bool
}

// Sender emits discovery frames. The engine implements it so the manager stays
// independent of framing and signing.
type Sender interface {
	SendAnnounce(ctx context.Context, dst netip.AddrPort, broadcast bool) error
	SendDiscover(ctx context.Context, dst netip.AddrPort, broadcast bool) error
}

// Options configures the manager.
type Options struct {
	Self          proto.SenderID
	Name          string
	Heartbeat     time.Duration
	PeerTTL       time.Duration
	ProbeCount    int
	ProbeInterval time.Duration
	StaticPeers   []netip.AddrPort
	Multicast     bool
}

// Manager owns the peer table.
type Manager struct {
	opts  Options
	clock clock.Clock
	log   *slog.Logger

	mu     sync.RWMutex
	peers  map[proto.SenderID]*Peer
	static map[netip.AddrPort]*StaticPeer

	seq     atomic.Int64
	started atomic.Bool
	wg      sync.WaitGroup
}

// New builds a manager. static peers are recorded as unreachable until an
// ANNOUNCE arrives from them.
func New(opts Options, clk clock.Clock, log *slog.Logger) *Manager {
	if clk == nil {
		clk = clock.Real{}
	}
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{
		opts:   opts,
		clock:  clk,
		log:    log,
		peers:  map[proto.SenderID]*Peer{},
		static: map[netip.AddrPort]*StaticPeer{},
	}
	for _, addr := range opts.StaticPeers {
		m.static[addr] = &StaticPeer{Addr: addr}
	}
	return m
}

// Start launches heartbeat, sweep and startup probe goroutines.
func (m *Manager) Start(ctx context.Context, s Sender) {
	if m.started.Swap(true) {
		return
	}
	m.wg.Add(3)
	go func() {
		defer m.wg.Done()
		m.heartbeatLoop(ctx, s)
	}()
	go func() {
		defer m.wg.Done()
		m.sweepLoop(ctx)
	}()
	go func() {
		defer m.wg.Done()
		m.probeLoop(ctx, s)
	}()
}

// Wait blocks until all manager goroutines stop.
func (m *Manager) Wait() { m.wg.Wait() }

// NextSeq returns a monotonically increasing announce sequence number.
func (m *Manager) NextSeq() int64 { return m.seq.Add(1) }

// Options returns the manager options (for diagnostics).
func (m *Manager) Options() Options { return m.opts }

func (m *Manager) heartbeatLoop(ctx context.Context, s Sender) {
	if m.opts.Heartbeat <= 0 {
		return
	}
	ticker := time.NewTicker(m.opts.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.beat(ctx, s, true)
		}
	}
}

func (m *Manager) beat(ctx context.Context, s Sender, jitter bool) {
	if jitter && m.opts.Heartbeat > 0 {
		// Spread announcements so every node does not fire at the same instant.
		delay := time.Duration(m.seq.Load()%7) * (m.opts.Heartbeat / 70)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
	if m.opts.Multicast {
		if err := s.SendAnnounce(ctx, netip.AddrPort{}, true); err != nil {
			m.log.Debug("discovery: multicast announce failed", "err", err)
		}
	}
	for addr := range m.static {
		if err := s.SendAnnounce(ctx, addr, false); err != nil {
			m.log.Debug("discovery: static announce failed", "addr", addr, "err", err)
		}
	}
}

func (m *Manager) probeLoop(ctx context.Context, s Sender) {
	for i := 0; i < m.opts.ProbeCount; i++ {
		if ctx.Err() != nil {
			return
		}
		if m.opts.Multicast {
			if err := s.SendDiscover(ctx, netip.AddrPort{}, true); err != nil {
				m.log.Debug("discovery: multicast probe failed", "err", err)
			}
		}
		for addr := range m.static {
			if err := s.SendDiscover(ctx, addr, false); err != nil {
				m.log.Debug("discovery: static probe failed", "addr", addr, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.opts.ProbeInterval):
		}
	}
}

func (m *Manager) sweepLoop(ctx context.Context) {
	interval := m.opts.PeerTTL / 3
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Sweep()
		}
	}
}

// Sweep removes expired dynamic peers. Exposed for tests and the listener.
func (m *Manager) Sweep() {
	now := m.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, p := range m.peers {
		if p.Static {
			continue
		}
		if now.Sub(p.LastSeen) > m.opts.PeerTTL {
			delete(m.peers, id)
			m.log.Info("peer expired", "name", p.Name, "id", id.Hex(), "addr", p.Addr)
		}
	}
	for addr, sp := range m.static {
		if sp.Seen && now.Sub(sp.LastSeen) > m.opts.PeerTTL {
			sp.Seen = false
			m.log.Info("static peer silent", "addr", addr, "since", sp.LastSeen.Format(time.RFC3339))
		}
	}
}

// Observe records an ANNOUNCE from id/addr. It returns the stored peer and
// whether it was newly learned. Announcements from ourselves are ignored.
func (m *Manager) Observe(id proto.SenderID, a proto.Announce, addr netip.AddrPort, iface string) (Peer, bool) {
	if a.Node == "" {
		a.Node = addr.String()
	}
	if id == m.opts.Self {
		return Peer{}, false
	}
	now := m.clock.Now()
	_, isStatic := m.static[addr]
	source := SourceDirect
	if isStatic {
		source = SourceStatic
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sp, ok := m.static[addr]; ok {
		sp.LastSeen = now
		sp.Seen = true
	}
	existing, ok := m.peers[id]
	if ok && a.Seq > 0 && existing.Seq > 0 && a.Seq < existing.Seq {
		// Out of order announcement: refresh liveness but keep the newer data.
		existing.LastSeen = now
		if !existing.Static && source == SourceStatic {
			existing.Static = true
		}
		return *existing, false
	}
	if ok {
		existing.LastSeen = now
		existing.Name = a.Node
		existing.Seq = a.Seq
		existing.Source = source
		existing.Static = existing.Static || isStatic
		if existing.Addr != addr {
			m.log.Info("peer address changed", "name", a.Node, "id", id.Hex(), "old", existing.Addr, "new", addr)
			existing.Addr = addr
		}
		if iface != "" {
			existing.Iface = iface
		}
		return *existing, false
	}
	p := &Peer{
		SenderID: id,
		Name:     a.Node,
		Addr:     addr,
		Source:   source,
		Static:   isStatic,
		LastSeen: now,
		Seq:      a.Seq,
		Iface:    iface,
	}
	m.peers[id] = p
	m.log.Info("peer discovered", "name", p.Name, "id", p.SenderID.Hex(), "addr", p.Addr, "source", string(p.Source), "iface", iface)
	return *p, true
}

// TouchStatic marks a static address as seen without a full ANNOUNCE payload.
func (m *Manager) TouchStatic(addr netip.AddrPort) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sp, ok := m.static[addr]; ok {
		sp.LastSeen = m.clock.Now()
		sp.Seen = true
	}
}

// Remove drops a peer (BYE or self-identification).
func (m *Manager) Remove(id proto.SenderID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.peers[id]; ok {
		delete(m.peers, id)
		m.log.Info("peer left", "name", p.Name, "id", id.Hex(), "addr", p.Addr)
	}
}

// Peers returns a snapshot sorted by name then address.
func (m *Manager) Peers() []Peer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Peer, 0, len(m.peers))
	for _, p := range m.peers {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Addr.String() < out[j].Addr.String()
	})
	return out
}

// Statics returns the static peer reachability table.
func (m *Manager) Statics() []StaticPeer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StaticPeer, 0, len(m.static))
	for _, sp := range m.static {
		out = append(out, *sp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addr.String() < out[j].Addr.String() })
	return out
}

// ErrPeerNotFound is returned when a target cannot be resolved.
var ErrPeerNotFound = errors.New("discovery: peer not found")

// ErrAmbiguousPeer is returned when a name prefix matches several peers.
var ErrAmbiguousPeer = errors.New("discovery: ambiguous peer name")

// Resolve finds a peer by exact name, then by unique case-insensitive prefix.
func (m *Manager) Resolve(target string) (Peer, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Peer{}, ErrPeerNotFound
	}
	peers := m.Peers()
	var exact, prefix []Peer
	for _, p := range peers {
		if strings.EqualFold(p.Name, target) {
			exact = append(exact, p)
		}
		if strings.HasPrefix(strings.ToLower(p.Name), strings.ToLower(target)) {
			prefix = append(prefix, p)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return Peer{}, fmt.Errorf("%w: %q matches %d peers", ErrAmbiguousPeer, target, len(exact))
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		names := make([]string, 0, len(prefix))
		for _, p := range prefix {
			names = append(names, p.Name)
		}
		return Peer{}, fmt.Errorf("%w: %q matches %s", ErrAmbiguousPeer, target, strings.Join(names, ", "))
	}
	return Peer{}, fmt.Errorf("%w: %q", ErrPeerNotFound, target)
}

// String renders a peer for logs.
func (p Peer) String() string {
	if p.Name == "" {
		return p.Addr.String()
	}
	return fmt.Sprintf("%s (%s)", p.Name, p.Addr)
}
