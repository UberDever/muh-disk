//go:build linux && !android

package replica

import (
	"net"
	"net/netip"
	"testing"
)

func TestLinuxOutboundSource(t *testing.T) {
	for _, tc := range []struct {
		ip   netip.Addr
		auto bool
	}{
		{},           // Local command
		{auto: true}, // Automatic LAN listener
		{ip: netip.MustParseAddr("127.0.0.1"), auto: true}, // Explicit override
	} {
		ip := tc.ip
		d, err := OpenLinuxDevice(t.TempDir(), ip, tc.auto, new(Journal))
		must(t, err)
		defer d.Close()
		network := d.host.network
		route, _ := network.current()
		want := netip.MustParseAddr("127.0.0.1")
		if tc.auto && !ip.IsValid() {
			if lan := linuxLAN(); lan.IsValid() {
				want = lan
			}
		}
		if len(route.ips) != 1 || route.ips[0] != want {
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

func TestLANSelection(t *testing.T) {
	const active = net.FlagUp | net.FlagRunning | net.FlagBroadcast
	ip := netip.MustParseAddr
	var candidates []lanAddress
	for _, iface := range []struct {
		addr           string
		flags          net.Flags
		physical, wifi bool
	}{
		{"127.0.0.1", net.FlagUp | net.FlagRunning | net.FlagLoopback, false, false},
		{"169.254.253.53", active, false, false},                     // spllt0
		{"172.17.0.1", net.FlagUp | net.FlagBroadcast, false, false}, // docker0
		{"172.18.0.1", net.FlagUp | net.FlagBroadcast, false, false}, // br-*
		{"192.168.0.1", active, false, false},                        // active bridge
		{"192.168.0.2", active &^ net.FlagRunning, true, true},
		{"192.168.0.3", active | net.FlagPointToPoint, true, false},
		{"fe80::1", active, true, true},
		{"192.168.0.102", active, true, true}, // wlp0s20f3
	} {
		if lanAdapter(iface.flags, iface.physical) {
			candidates = append(candidates, lanAddress{ip(iface.addr), iface.wifi})
		}
	}
	if got := selectLAN(candidates); got != ip("192.168.0.102") {
		t.Fatal(got)
	}
	if got := selectLAN([]lanAddress{{ip("203.0.113.1"), false}, {ip("169.254.253.53"), true}, {ip("fd00::1"), true}}); got.IsValid() {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		a, b lanAddress
		want string
	}{
		{lanAddress{ip("10.0.0.1"), true}, lanAddress{ip("192.168.1.9"), false}, "192.168.1.9"},
		{lanAddress{ip("192.168.0.1"), false}, lanAddress{ip("192.168.1.9"), true}, "192.168.1.9"},
		{lanAddress{ip("172.16.0.2"), false}, lanAddress{ip("172.16.0.1"), false}, "172.16.0.1"},
	} {
		for _, order := range [][]lanAddress{{tc.a, tc.b}, {tc.b, tc.a}} {
			if got := selectLAN(order); got != ip(tc.want) {
				t.Fatal(order, got)
			}
		}
	}
}
