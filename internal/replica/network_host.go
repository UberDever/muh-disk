//go:build !android

package replica

import (
	"net/netip"
)

// Native integration tests run complete replicas on the host's loopback.
func systemPeerNetwork() *peerNetwork {
	n := newPeerNetwork(func(peerRoute, uintptr) error { return nil })
	n.set(peerRoute{handle: 1, iface: "lo", ips: []netip.Addr{netip.MustParseAddr("127.0.0.1")}})
	return n
}
