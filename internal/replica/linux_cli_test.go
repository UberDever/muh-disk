//go:build linux && !android

package replica

import (
	"net"
	"net/netip"
	"testing"
)

func TestLinuxOutboundSource(t *testing.T) {
	for _, ip := range []netip.Addr{{}, netip.MustParseAddr("127.0.0.1")} {
		d, err := OpenLinuxDevice(t.TempDir(), ip, new(Journal))
		must(t, err)
		defer d.Close()
		network := d.host.network
		route, _ := network.current()
		if len(route.ips) != 1 || !route.ips[0].IsLoopback() {
			t.Fatal("unexpected listener", route.ips)
		}
		if !ip.IsValid() {
			if network.source != nil {
				t.Fatal("default dial bound to", network.source)
			}
		} else if addr, ok := network.source.(*net.TCPAddr); !ok || addr.AddrPort().Addr().Unmap() != ip {
			t.Fatal("explicit source lost", network.source)
		}
	}
}
