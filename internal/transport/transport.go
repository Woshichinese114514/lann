// Package transport moves protocol frames over UDP, including per-interface
// multicast.
package transport

import (
	"context"
	"net/netip"
)

// IfaceInfo describes a network interface considered for multicast.
type IfaceInfo struct {
	Name      string
	Index     int
	IPv4      netip.Addr
	Up        bool
	Loopback  bool
	Multicast bool
	Virtual   bool
	Joined    bool
}

// Options configures the UDP transport.
type Options struct {
	Port             int
	MulticastPort    int
	Group            netip.Addr
	MaxFrame         int
	Interfaces       []string
	Exclude          []string
	MulticastTTL     int
	DisableMulticast bool
}

// Packet is one received datagram.
type Packet struct {
	Data       []byte
	Src        netip.AddrPort
	IfaceIndex int
	IfaceName  string
	Dst        netip.Addr
	Multicast  bool
}

// Transport is the frame transport seam. UDP is the v1 implementation; a QUIC
// implementation can be substituted later.
type Transport interface {
	SendUnicast(ctx context.Context, dst netip.AddrPort, frame []byte) error
	SendMulticast(ctx context.Context, frame []byte) (int, error)
	Recv(ctx context.Context) (Packet, error)
	Interfaces() []IfaceInfo
	MulticastEnabled() bool
	Close() error
}
