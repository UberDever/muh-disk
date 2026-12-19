//go:build linux && !android

package replica

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
)

func lanAdapter(flags net.Flags, physical bool) bool {
	const required = net.FlagUp | net.FlagRunning | net.FlagBroadcast
	return physical && flags&required == required && flags&(net.FlagLoopback|net.FlagPointToPoint) == 0
}

type lanAddress struct {
	ip       netip.Addr
	wireless bool
}

func (a lanAddress) rank() int {
	if !a.ip.Is4() || !a.ip.IsPrivate() {
		return 0
	}
	score := 1
	if a.wireless {
		score++
	}
	if b := a.ip.As4(); b[0] == 192 && b[1] == 168 {
		score += 2
	}
	return score
}

// Keep invite and serve deterministic even if interface enumeration changes.
func selectLAN(addrs []lanAddress) netip.Addr {
	var best netip.Addr
	score := 0
	for _, a := range addrs {
		if n := a.rank(); n > score || n == score && n > 0 && a.ip.Less(best) {
			best, score = a.ip, n
		}
	}
	return best
}

func linuxLAN() netip.Addr {
	interfaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}
	}
	var candidates []lanAddress
	for _, iface := range interfaces {
		// Physical adapters (including VM NICs) have a backing device.
		// Tunnels, bridges and veth pairs are virtual even when up.
		dir := filepath.Join("/sys/class/net", iface.Name)
		_, deviceErr := os.Stat(filepath.Join(dir, "device"))
		if !lanAdapter(iface.Flags, deviceErr == nil) {
			continue
		}
		_, wifiErr := os.Stat(filepath.Join(dir, "wireless"))
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if network, ok := addr.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(network.IP); ok {
					candidates = append(candidates, lanAddress{ip.Unmap(), wifiErr == nil})
				}
			}
		}
	}
	return selectLAN(candidates)
}
