package replica

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestWifiSelectionBehindVPN(t *testing.T) {
	n := newPeerNetwork(nil)
	w := wifiTracker{network: n}
	ip := netip.MustParseAddr("192.168.10.11")
	for _, c := range []struct {
		id                uint64
		wifi, vpn, notVPN bool
	}{
		{1, true, true, false},  // Android can report Wi-Fi as a VPN's underlying transport.
		{2, false, false, true}, // cellular
		{3, true, false, false}, // missing Android's direct-network capability
		{4, true, false, true},
	} {
		w.update(c.id, func(s *wifiCandidate) {
			s.wifi, s.vpn, s.notVPN = c.wifi, c.vpn, c.notVPN
			s.checked, s.allowed = true, c.id != 4
			s.iface, s.ips = "wlan0", []netip.Addr{ip}
		})
	}
	if route, _ := n.current(); route.handle != 0 {
		t.Fatal("selected a VPN, cellular, or blocked network", route)
	}
	w.update(4, func(s *wifiCandidate) { s.allowed = true })
	route, live := n.current()
	if route.handle != 4 || route.ips[0] != ip {
		t.Fatal("did not select the available Wi-Fi network", route)
	}
	n.policyChanged()
	if live.Err() == nil {
		t.Fatal("default VPN change kept the old sockets alive")
	}
	_, live = n.current()
	w.update(4, func(s *wifiCandidate) { s.allowed = false })
	if live.Err() == nil {
		t.Fatal("blocked Wi-Fi kept its old route alive")
	}
	if route, _ := n.current(); route.handle != 0 || !strings.Contains(route.problem, "VPN") {
		t.Fatal("missing blocked Wi-Fi diagnostic", route)
	}
}

func TestOfflineCommitAndWifiReturn(t *testing.T) {
	remote := openTest(t, "tablet")
	server, lookups := testWifiDNS(t)
	var binds atomic.Int32
	n := newPeerNetwork(func(r peerRoute, fd uintptr) error {
		if r.handle != 7 {
			return errors.New("wrong Wi-Fi network handle")
		}
		binds.Add(1)
		return nil
	})
	phone, err := openRepo(t.TempDir(), "phone", "", &Journal{}, n)
	must(t, err)
	t.Cleanup(phone.Close)
	p := peerFor(remote)
	_, port, err := net.SplitHostPort(p.Address)
	must(t, err)
	p.Address = net.JoinHostPort("tablet.test", port)
	must(t, phone.Peer(p, false))
	must(t, remote.Peer(peerFor(phone), false))
	must(t, phone.Add("offline.md", strings.NewReader("local commit")))
	must(t, phone.Mark([]string{"offline.md"}, "Stage"))
	err = phone.CommitSync([]Peer{p})
	if err == nil || !strings.Contains(err.Error(), "Wi-Fi") {
		t.Fatalf("offline sync returned %v", err)
	}
	h, _ := phone.Heads()
	if h == "" || binds.Load() != 0 || lookups.Load() != 0 {
		t.Fatal("offline commit or fail-closed routing failed")
	}
	if invite, why := phone.Invitation(); invite != "" || why == "" {
		t.Fatal(invite, why)
	}
	link := peerRoute{handle: 7, iface: "lo", ips: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, dns: []netip.AddrPort{server}}
	n.set(link)
	var invite string
	for until := time.Now().Add(2 * time.Second); invite == "" && time.Now().Before(until); {
		invite, _ = phone.Invitation()
		if invite == "" {
			time.Sleep(time.Millisecond)
		}
	}
	if want := peerFor(phone).Address + "#" + phone.ID; invite != want {
		t.Fatalf("got invitation %q, want %q", invite, want)
	}
	_, port, err = net.SplitHostPort(peerFor(phone).Address)
	must(t, err)
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.2", port), time.Second); err == nil {
		conn.Close()
		t.Fatal("listener accepted a connection on a different local address")
	}
	if rh, _ := remote.Heads(); rh != "" || lookups.Load() != 0 {
		t.Fatal("restoring the listener started a sync")
	}
	must(t, phone.Sync([]Peer{p}))
	if rh, _ := remote.Heads(); rh != h || lookups.Load() == 0 || binds.Load() < 2 {
		t.Fatal("manual sync missed the Wi-Fi socket or scoped DNS")
	}
	n.set(peerRoute{problem: wifiUnavailable})
	if invite, _ := phone.Invitation(); invite != "" {
		t.Fatal("stale invitation after disconnect", invite)
	}
}

func TestWifiBindingFailureStopsPeerRequest(t *testing.T) {
	b := openTest(t, "tablet")
	n := newPeerNetwork(func(peerRoute, uintptr) error { return syscall.EPERM })
	n.set(peerRoute{handle: 9, iface: "lo", ips: []netip.Addr{netip.MustParseAddr("127.0.0.1")}})
	a, err := openRepo(t.TempDir(), "phone", "", &Journal{}, n)
	must(t, err)
	defer a.Close()
	must(t, b.Peer(peerFor(a), false))
	_, _, err = a.request(context.Background(), peerFor(b), "GET", "/v3/tip", "", nil, 0)
	if !errors.Is(err, syscall.EPERM) || !strings.Contains(err.Error(), "VPN") {
		t.Fatalf("expected Wi-Fi policy error, got %v", err)
	}
	if invite, why := a.Invitation(); invite != "" || !strings.Contains(why, "Wi-Fi") {
		t.Fatalf("unbound invitation: %q, %q", invite, why)
	}
}

func TestWifiInvitationAddresses(t *testing.T) {
	got := wifiAddresses("wlan0", "fe80::a%2\n::1\nfdab::1\n0.0.0.0\n192.168.1.3\n224.0.0.1")
	want := []string{"192.168.1.3", "fdab::1", "fe80::a%wlan0"}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestWifiDNSHonorsNetworkPolicy(t *testing.T) {
	server, queries := testWifiDNS(t)
	var binds atomic.Int32
	n := newPeerNetwork(func(peerRoute, uintptr) error { binds.Add(1); return syscall.EPERM })
	route := peerRoute{handle: 7, iface: "lo", dns: []netip.AddrPort{server}, privateDNS: true}
	if _, err := n.resolve(context.Background(), route, "tablet.test"); err == nil || !strings.Contains(err.Error(), "Private DNS") || binds.Load() != 0 {
		t.Fatalf("private DNS should require an IP invitation: %v, %d sockets", err, binds.Load())
	}
	route.privateDNS = false
	if _, err := n.resolve(context.Background(), route, "tablet.test"); err == nil || binds.Load() == 0 || queries.Load() != 0 {
		t.Fatalf("denied Wi-Fi DNS binding: %v, %d binds, %d queries", err, binds.Load(), queries.Load())
	}
}

func testWifiDNS(t *testing.T) (netip.AddrPort, *atomic.Int32) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	must(t, err)
	var queries atomic.Int32
	done := make(chan struct{})
	t.Cleanup(func() { conn.Close(); <-done })
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for {
			n, client, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			q := m.Questions[0]
			if q.Name.String() != "tablet.test." {
				continue
			}
			queries.Add(1)
			m.Response = true
			if q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 60},
					Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				}}
			}
			packet, err := m.Pack()
			if err == nil {
				_, _ = conn.WriteToUDP(packet, client)
			}
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort(), &queries
}
