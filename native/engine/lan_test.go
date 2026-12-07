package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

func TestLANCandidatesAreNumericAndDirectlyConnected(t *testing.T) {
	routes := lanRoutes{
		{prefix: netip.MustParsePrefix("192.168.3.0/24")},
		{prefix: netip.MustParsePrefix("2001:db8:1::/64")},
		{prefix: netip.MustParsePrefix("fe80::/64")},
	}
	for _, tc := range []struct {
		address string
		allowed bool
	}{
		{"192.168.3.8:4771", true}, {"192.168.4.8:4771", false}, {"1.1.1.1:4771", false},
		{"[2001:db8:1::17]:4772", true}, {"[2001:db8:2::17]:4772", false}, {"[fe80::8]:4771", true},
		{"[ff02::1]:4771", false}, {"[::]:4771", false}, {"0.0.0.0:4771", false},
	} {
		t.Run(tc.address, func(t *testing.T) {
			p := content.Peer{Address: tc.address, ID: "unchanged"}
			got := routes.candidates(t.Context(), p)
			if tc.allowed {
				if !slices.Equal(got, []content.Peer{p}) {
					t.Fatalf("got %v", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("out-of-scope address selected: %v", got)
			}
		})
	}
	defaultRoute := LANLink{Prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}, Bind: func(uintptr) error { return nil }}
	unbound := LANLink{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	for _, ctx := range []context.Context{WithLAN(t.Context()), WithLAN(t.Context(), defaultRoute), WithLAN(t.Context(), unbound)} {
		got, err := currentLAN(ctx)
		if err != nil || len(got) != 0 {
			t.Fatalf("unusable link supplied eligible routes: %v, %v", got, err)
		}
	}
}

func TestScheduledPeersRequireReversePairingAndBoundTransport(t *testing.T) {
	ctx := t.Context()
	a, b, c := testRepo(t, "local"), testRepo(t, "paired"), testRepo(t, "unpaired")
	startServer(t, b, ctx)
	startServer(t, c, ctx)
	endpoint := func(e *Engine) content.Peer {
		return content.Peer{Address: fmt.Sprintf("127.0.0.1:%d", e.view().Port), ID: e.node.ID()}
	}
	trusted := endpoint(b)
	if err := b.update(func(s *record) { s.Peers = []content.Peer{endpoint(a)} }); err != nil {
		t.Fatal(err)
	}
	wrong := content.Peer{ID: a.node.ID(), Address: trusted.Address}
	hostname := content.Peer{ID: trusted.ID, Address: fmt.Sprintf("localhost:%d", b.view().Port)}
	if err := a.update(func(s *record) { s.Peers = []content.Peer{wrong, endpoint(c), hostname} }); err != nil {
		t.Fatal(err)
	}
	// Prime the unrestricted connection pool before a bound dial is denied.
	if _, err := a.node.Head(ctx, trusted); err != nil {
		t.Fatal(err)
	}
	prefix := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	denied := WithLAN(ctx, LANLink{Prefixes: prefix, Bind: func(uintptr) error { return errors.New("link disappeared") }})
	if _, peers, err := a.scheduledPeers(denied); err != nil || len(peers) != 0 {
		t.Fatalf("scheduled probe escaped its network: %v, %v", peers, err)
	}
	var binds atomic.Int32
	bound := WithLAN(ctx, LANLink{Prefixes: prefix, Bind: func(uintptr) error { binds.Add(1); return nil }})
	cycle, peers, err := a.scheduledPeers(bound)
	if err != nil || !slices.Equal(peers, []content.Peer{trusted}) || binds.Load() == 0 {
		t.Fatalf("reachable pinned subset %v, binds %d, error %v", peers, binds.Load(), err)
	}
	// A later pack/block request inherits that cycle's dialer as well. This
	// endpoint is reachable through ordinary loopback, but outside its routes.
	forbidden := content.Peer{ID: b.node.ID(), Address: fmt.Sprintf("[::1]:%d", b.view().Port)}
	if _, err := a.node.Head(cycle, forbidden); err == nil {
		t.Fatal("out-of-scope address accepted during the cycle")
	}
}

func TestLANLookupUsesAdvertisedNameserver(t *testing.T) {
	// The local router carries DNS for this LAN. A rejected platform bind must
	// reject its queries as well, even if the host resolver is configured differently.
	var attempts atomic.Int32
	link := LANLink{Zone: "wifi", Prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, DNS: []netip.Addr{netip.MustParseAddr("192.0.2.53")}, Bind: func(uintptr) error { attempts.Add(1); return errors.New("test network unavailable") }}
	ctx, cancel := context.WithTimeout(WithLAN(t.Context(), link), time.Second)
	defer cancel()
	routes, err := currentLAN(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ips, err := routes.lookup(ctx, "scheduled-peer.muh-disk.test."); err == nil || len(ips) != 0 || attempts.Load() == 0 {
		t.Fatalf("DNS addresses %v, error %v, on-link attempts %d", ips, err, attempts.Load())
	}
}
