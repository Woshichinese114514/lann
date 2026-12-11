package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/ipv4"

	"lann/internal/proto"
)

type mcastIface struct {
	info  IfaceInfo
	iface *net.Interface
}

// UDPTransport is a single-socket UDP transport that both receives unicast and
// multicast and sends per-interface multicast.
type UDPTransport struct {
	conn      *net.UDPConn
	pc        *ipv4.PacketConn
	group     *net.UDPAddr
	groupIP   netip.Addr
	port      int
	mcastPort int
	maxFrame  int
	log       *slog.Logger
	ifaces    []IfaceInfo
	joined    []mcastIface
	sendIfaces []mcastIface
	byIndex   map[int]string
	sendMu    sync.Mutex // serialises SetMulticastInterface + WriteTo
	closed    atomic.Bool
}

// Open binds the UDP socket and joins the multicast group on selected interfaces.
func Open(ctx context.Context, opts Options, log *slog.Logger) (*UDPTransport, error) {
	if log == nil {
		log = slog.Default()
	}
	if !opts.Group.IsValid() || !opts.Group.Is4() || !opts.Group.IsMulticast() {
		return nil, fmt.Errorf("transport: group %s is not IPv4 multicast", opts.Group)
	}
	if opts.MaxFrame <= 0 {
		opts.MaxFrame = proto.MaxFrame
	}
	if opts.MulticastTTL <= 0 {
		opts.MulticastTTL = 1
	}
	ifaces, err := SelectInterfaces(opts.Interfaces, opts.Exclude)
	if err != nil {
		return nil, err
	}
	lc := net.ListenConfig{Control: reuseAddrControl}
	raw, err := lc.ListenPacket(ctx, "udp4", fmt.Sprintf("0.0.0.0:%d", opts.Port))
	if err != nil {
		return nil, fmt.Errorf("transport: bind udp4 :%d: %w", opts.Port, err)
	}
	udp, ok := raw.(*net.UDPConn)
	if !ok {
		_ = raw.Close()
		return nil, errors.New("transport: unexpected packet conn type")
	}
	pc := ipv4.NewPacketConn(udp)
	// Control messages are advisory: Windows does not provide them.
	if err := pc.SetControlMessage(ipv4.FlagInterface|ipv4.FlagDst, true); err != nil {
		log.Debug("transport: control messages unavailable", "err", err)
	}
	if err := pc.SetMulticastTTL(opts.MulticastTTL); err != nil {
		log.Debug("transport: set multicast ttl", "err", err)
	}
	if err := pc.SetMulticastLoopback(true); err != nil {
		log.Debug("transport: set multicast loopback", "err", err)
	}
	// Larger socket buffers keep fire-and-forget bursts from overflowing the
	// kernel queue; acknowledged traffic is unaffected.
	if err := udp.SetReadBuffer(4 << 20); err != nil {
		log.Debug("transport: set read buffer", "err", err)
	}
	if err := udp.SetWriteBuffer(1 << 20); err != nil {
		log.Debug("transport: set write buffer", "err", err)
	}
	boundPort := opts.Port
	if local, ok := udp.LocalAddr().(*net.UDPAddr); ok {
		boundPort = local.Port
	}
	mcastPort := opts.MulticastPort
	if mcastPort <= 0 {
		mcastPort = boundPort
	}
	t := &UDPTransport{
		conn:      udp,
		pc:        pc,
		groupIP:   opts.Group,
		port:      boundPort,
		mcastPort: mcastPort,
		maxFrame:  opts.MaxFrame,
		log:       log,
		ifaces:    ifaces,
		byIndex:   map[int]string{},
	}
	group := &net.UDPAddr{IP: net.IP(opts.Group.AsSlice()), Port: mcastPort}
	t.group = group
	for i := range t.ifaces {
		t.byIndex[t.ifaces[i].Index] = t.ifaces[i].Name
	}
	if opts.DisableMulticast {
		log.Info("transport: multicast disabled by configuration; using unicast only")
	} else {
		for i := range ifaces {
			info := ifaces[i]
			if info.Virtual {
				log.Debug("transport: skipping multicast on virtual interface", "iface", info.Name)
				continue
			}
			ni, err := net.InterfaceByIndex(info.Index)
			if err != nil {
				log.Warn("transport: interface lookup failed", "iface", info.Name, "err", err)
				continue
			}
			t.sendIfaces = append(t.sendIfaces, mcastIface{info: info, iface: ni})
			if err := pc.JoinGroup(ni, group); err != nil {
				log.Warn("transport: join multicast group failed", "iface", info.Name, "group", group.IP, "err", err)
				continue
			}
			t.ifaces[i].Joined = true
			t.joined = append(t.joined, mcastIface{info: t.ifaces[i], iface: ni})
		}
		if len(t.joined) == 0 {
			log.Warn("transport: no joined multicast interfaces; discovery will rely on static peers", "hint", "use --interface or --no-multicast")
		}
	}
	return t, nil
}

// Interfaces returns the selected interfaces (with Joined set for multicast).
func (t *UDPTransport) Interfaces() []IfaceInfo {
	out := make([]IfaceInfo, len(t.ifaces))
	copy(out, t.ifaces)
	return out
}

// MulticastEnabled reports whether at least one interface joined the group, so
// multicast frames can be received.
func (t *UDPTransport) MulticastEnabled() bool { return len(t.joined) > 0 }

// MulticastCapable reports whether multicast frames can be sent, even if this
// socket only bound an ephemeral port (the send command does that).
func (t *UDPTransport) MulticastCapable() bool { return len(t.sendIfaces) > 0 }

// Group returns the configured multicast group address.
func (t *UDPTransport) Group() netip.Addr { return t.groupIP }

// MulticastPort returns the port multicast frames are sent to.
func (t *UDPTransport) MulticastPort() int { return t.mcastPort }

// Port returns the bound UDP port.
func (t *UDPTransport) Port() int { return t.port }

// SendUnicast sends one frame to dst.
func (t *UDPTransport) SendUnicast(ctx context.Context, dst netip.AddrPort, frame []byte) error {
	if t.closed.Load() {
		return net.ErrClosed
	}
	if !dst.IsValid() || dst.Port() == 0 {
		return errors.New("transport: invalid unicast destination")
	}
	if len(frame) > t.maxFrame {
		return fmt.Errorf("transport: frame of %d bytes exceeds max_frame %d", len(frame), t.maxFrame)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	n, err := t.pc.WriteTo(frame, nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		return fmt.Errorf("transport: send to %s: %w", dst, err)
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}

// SendMulticast sends one frame once per joined interface and reports how many
// sends succeeded.
func (t *UDPTransport) SendMulticast(ctx context.Context, frame []byte) (int, error) {
	if t.closed.Load() {
		return 0, net.ErrClosed
	}
	if len(frame) > t.maxFrame {
		return 0, fmt.Errorf("transport: frame of %d bytes exceeds max_frame %d", len(frame), t.maxFrame)
	}
	if len(t.sendIfaces) == 0 {
		return 0, ErrNoMulticastInterfaces
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	sent := 0
	var errs []error
	for _, mi := range t.sendIfaces {
		if err := t.pc.SetMulticastInterface(mi.iface); err != nil {
			errs = append(errs, fmt.Errorf("iface %s: %w", mi.info.Name, err))
			continue
		}
		if _, err := t.pc.WriteTo(frame, nil, t.group); err != nil {
			errs = append(errs, fmt.Errorf("iface %s: %w", mi.info.Name, err))
			continue
		}
		sent++
	}
	if sent == 0 {
		return 0, fmt.Errorf("transport: multicast send failed on all interfaces: %w", errors.Join(errs...))
	}
	for _, err := range errs {
		t.log.Debug("transport: multicast send failed", "err", err)
	}
	return sent, nil
}

// Recv blocks until a frame arrives or ctx is cancelled. Oversized datagrams
// are dropped and logged at debug level.
func (t *UDPTransport) Recv(ctx context.Context) (Packet, error) {
	buf := make([]byte, 65535)
	for {
		if err := ctx.Err(); err != nil {
			return Packet{}, err
		}
		if t.closed.Load() {
			return Packet{}, net.ErrClosed
		}
		_ = t.conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, cm, src, err := t.pc.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if ctx.Err() != nil {
				return Packet{}, ctx.Err()
			}
			return Packet{}, fmt.Errorf("transport: receive: %w", err)
		}
		if n > t.maxFrame {
			t.log.Debug("transport: dropping oversized datagram", "bytes", n, "max", t.maxFrame)
			continue
		}
		udpSrc, ok := src.(*net.UDPAddr)
		if !ok {
			continue
		}
		srcAP, ok := netip.AddrFromSlice(udpSrc.IP)
		if !ok {
			continue
		}
		pkt := Packet{
			Data: append([]byte(nil), buf[:n]...),
			Src:  netip.AddrPortFrom(srcAP.Unmap(), uint16(udpSrc.Port)), //nolint:gosec // port fits 16 bits
		}
		if cm != nil {
			pkt.IfaceIndex = cm.IfIndex
			pkt.IfaceName = t.byIndex[cm.IfIndex]
			if dst, ok := netip.AddrFromSlice(cm.Dst); ok {
				pkt.Dst = dst.Unmap()
				pkt.Multicast = pkt.Dst.IsMulticast()
			}
		}
		return pkt, nil
	}
}

// Close releases the socket.
func (t *UDPTransport) Close() error {
	if t.closed.Swap(true) {
		return nil
	}
	return t.conn.Close()
}
