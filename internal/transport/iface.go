package transport

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
)

// virtualPrefixes are interface names that usually only carry unicast traffic
// (Tailscale, ZeroTier, WireGuard, generic tun/tap). Multicast over these is
// unreliable, so they are skipped unless listed explicitly.
var virtualPrefixes = []string{
	"tailscale", "zt", "wg", "tun", "tap", "utun", "ipsec", "nordlynx", "proton",
}

// IsVirtual reports whether name looks like an overlay/VPN interface.
func IsVirtual(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range virtualPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// SelectInterfaces returns the interfaces to consider, honouring explicit
// includes and exclude patterns (filepath.Match syntax).
func SelectInterfaces(include, exclude []string) ([]IfaceInfo, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("transport: list interfaces: %w", err)
	}
	excluded := func(name string) bool {
		for _, pat := range exclude {
			if ok, _ := filepath.Match(pat, name); ok {
				return true
			}
		}
		return false
	}
	explicit := len(include) > 0
	if explicit {
		out := make([]IfaceInfo, 0, len(include))
		seen := map[string]bool{}
		for _, want := range include {
			found := false
			for _, ni := range all {
				if ni.Name != want {
					continue
				}
				found = true
				info, ok := describe(ni)
				if !ok {
					return nil, fmt.Errorf("transport: interface %s has no IPv4 address", ni.Name)
				}
				if !seen[ni.Name] {
					out = append(out, info)
					seen[ni.Name] = true
				}
			}
			if !found {
				return nil, fmt.Errorf("transport: interface %s not found", want)
			}
		}
		return out, nil
	}
	out := make([]IfaceInfo, 0, len(all))
	for _, ni := range all {
		info, ok := describe(ni)
		if !ok || !info.Up || info.Loopback || info.Virtual || !info.Multicast {
			continue
		}
		if excluded(ni.Name) {
			continue
		}
		out = append(out, info)
	}
	return out, nil
}

// describe extracts IPv4 and flags for one interface.
func describe(ni net.Interface) (IfaceInfo, bool) {
	info := IfaceInfo{
		Name:      ni.Name,
		Index:     ni.Index,
		Up:        ni.Flags&net.FlagUp != 0,
		Loopback:  ni.Flags&net.FlagLoopback != 0,
		Multicast: ni.Flags&net.FlagMulticast != 0,
		Virtual:   IsVirtual(ni.Name),
	}
	addrs, err := ni.Addrs()
	if err != nil {
		return info, false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if !ip.Is4() || ip.IsUnspecified() {
			continue
		}
		info.IPv4 = ip
		return info, true
	}
	return info, false
}

// ErrNoMulticastInterfaces is returned when multicast is requested but no
// interface supports it.
var ErrNoMulticastInterfaces = errors.New("transport: no multicast-capable interfaces")
