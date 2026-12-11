//go:build linux && !android

package replica

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
)

// OpenLinuxFolder listens on the selected interface address. A nil rules
// argument attaches an existing registry. A non-nil argument creates one.
func OpenLinuxFolder(root, folder string, ip netip.Addr, rules *string, journal *Journal) (*Repo, error) {
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() {
		return nil, errors.New("select a local unicast IP address")
	}
	n := newPeerNetwork(func(peerRoute, uintptr) error { return nil })
	n.source = &net.TCPAddr{IP: net.IP(ip.AsSlice()), Zone: ip.Zone()}
	n.set(peerRoute{handle: 1, iface: ip.Zone(), ips: []netip.Addr{ip}})
	if rules != nil {
		m, err := newMIMEPolicy(*rules)
		if err != nil {
			return nil, err
		}
		return openReplica(root, filepath.Base(folder), folder, journal, n, false, m)
	}
	if _, err := os.Stat(filepath.Join(folder, ".muh-disk", "registry.git", "HEAD")); err != nil {
		return nil, fmt.Errorf("open registry: %w", err)
	}
	return openRepo(root, filepath.Base(folder), folder, journal, n)
}

// WaitForCopies keeps the listener available until the target is materialized
// locally and each selected peer has acknowledged its checkout.
func (r *Repo) WaitForCopies(ctx context.Context, peers []Peer) error {
	target, _ := r.Heads()
	for {
		r.peerWake.mu.Lock()
		head, _, status := r.checkoutStatusLocked()
		changed := r.peerWake.listenLocked()
		r.peerWake.mu.Unlock()
		if head != target || status == "failed" {
			return errors.New("local checkout changed or failed")
		}
		if status == "ready" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
	for _, p := range peers {
		for {
			_, h, err := r.exchange(ctx, p, "GET", "/v3/tip?wait", target, nil, 0)
			if err != nil {
				return fmt.Errorf("%s: %w", p.Label(), err)
			}
			if h.Get("Muh-Head") != target {
				return fmt.Errorf("HEAD changed on %s", p.Label())
			}
			switch h.Get("Muh-Checkout") {
			case "ready":
				if h.Get("Muh-Checkpoint") != target {
					return fmt.Errorf("unexpected checkpoint on %s", p.Label())
				}
			case "working", "pending":
				continue
			default:
				return fmt.Errorf("%s could not confirm checkout", p.Label())
			}
			break
		}
	}
	return nil
}
