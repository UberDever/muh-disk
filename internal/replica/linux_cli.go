//go:build linux && !android

package replica

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
)

// OpenLinuxDevice binds both directions only when the owner selects an IP.
// Automatic LAN selection affects the listener only. Linux still routes outbound dials.
func OpenLinuxDevice(dir string, ip netip.Addr, autoLAN bool, journal *Journal) (*Device, error) {
	if ip.IsUnspecified() || ip.IsMulticast() {
		return nil, errors.New("select a local unicast IP address")
	}
	n := newPeerNetwork(func(peerRoute, uintptr) error { return nil })
	if ip.IsValid() {
		n.source = &net.TCPAddr{IP: net.IP(ip.AsSlice()), Zone: ip.Zone()}
	} else if autoLAN {
		ip = linuxLAN()
	}
	if !ip.IsValid() {
		ip = netip.MustParseAddr("127.0.0.1")
		if autoLAN {
			journal.Add("", "warning", "No active private IPv4 LAN address found. Listening locally only. Use --listen IP to select an address.")
		}
	}
	n.set(peerRoute{handle: 1, iface: ip.Zone(), ips: []netip.Addr{ip}})
	name, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	return newDevice(dir, journal, n, name)
}

// WaitForCopies keeps the listener available until the target is materialized
// locally and each selected peer has acknowledged its checkout.
func (r *Repo) WaitForCopies(ctx context.Context, peers []Peer) error {
	target, _ := r.Heads()
	for {
		r.peerWake.mu.Lock()
		head, _, status := r.checkoutStatusLocked()
		failure := r.peerWake.failure
		changed := r.peerWake.listenLocked()
		r.peerWake.mu.Unlock()
		if status == "failed" {
			return fmt.Errorf("local checkout failed: %w", failure)
		}
		if head != target {
			return errors.New("local checkout changed")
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

// ControlTransfers checks the entire selection under the worker lock. Never
// silently restart an active transfer or apply half of an invalid selection.
func (r *Repo) ControlTransfers(paths []string, all, retry bool) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if all == (len(paths) > 0) {
		return 0, errors.New("select paths or --all")
	}
	eligible := func(j *task) bool {
		if j == nil {
			return false
		}
		if retry {
			return j.State == "Failed" || j.State == "Cancelled"
		}
		return j.State == "Queued" || j.State == "Receiving"
	}
	selected := make([]string, 0, len(paths))
	if all {
		for path, j := range r.jobs {
			if eligible(j) {
				selected = append(selected, path)
			}
		}
	} else {
		seen := make(map[string]bool)
		for _, p := range paths {
			if !eligible(r.jobs[p]) {
				return 0, fmt.Errorf("no matching transfer for %q. Check transfer list", p)
			}
			if !seen[p] {
				selected = append(selected, p)
				seen[p] = true
			}
		}
	}
	if len(selected) > 0 {
		r.controlLocked(selected, retry)
	}
	return len(selected), nil
}
