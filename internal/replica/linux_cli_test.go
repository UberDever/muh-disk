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

func TestControlTransfersSelection(t *testing.T) {
	r := &Repo{log: new(Journal), jobs: map[string]*task{
		"a": {Transfer: Transfer{Path: "a", State: "Queued"}},
		"b": {Transfer: Transfer{Path: "b", State: "Receiving"}},
		"c": {Transfer: Transfer{Path: "c", State: "Complete"}},
	}}
	if _, err := r.ControlTransfers([]string{"a", "c"}, false, false); err == nil || r.jobs["a"].State != "Queued" {
		t.Fatal("partially applied invalid request")
	}
	if _, err := r.ControlTransfers([]string{"a"}, false, true); err == nil {
		t.Fatal("restarted queued task")
	}
	if n, err := r.ControlTransfers([]string{"a", "a"}, false, false); err != nil || n != 1 || r.jobs["a"].State != "Cancelled" {
		t.Fatal(n, err)
	}
	if n, err := r.ControlTransfers(nil, true, false); err != nil || n != 1 || r.jobs["b"].State != "Cancelled" || r.jobs["c"].State != "Complete" {
		t.Fatal(n, err)
	}
}
