//go:build linux && !android

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

// Pairing pins the certificate. A name is only a local way to look up that ID.
func pairedDevice(peers []replica.Peer, ref string) (replica.Peer, error) {
	var match replica.Peer
	var names int
	for _, p := range peers {
		if p.ID == ref {
			return p, nil
		}
		if ref != "" && p.Name == ref {
			match = p
			names++
		}
	}
	switch names {
	case 0:
		return replica.Peer{}, fmt.Errorf("unknown device %q. Run muh-disk devices and use a name or fingerprint", ref)
	case 1:
		return match, nil
	default:
		return replica.Peer{}, fmt.Errorf("multiple devices named %q. Use a fingerprint from muh-disk devices", ref)
	}
}

type offerLookup func(context.Context, string) ([]replica.Offer, error)

func listOffers(ctx context.Context, peers []replica.Peer, args []string, lookup offerLookup, out, warnings io.Writer) error {
	if len(args) > 1 {
		return errors.New("usage: muh-disk offers [NAME|ID]")
	}
	if len(args) == 1 {
		p, err := pairedDevice(peers, args[0])
		if err != nil {
			return err
		}
		peers = []replica.Peer{p}
	}
	if len(peers) == 0 {
		return errors.New("no paired devices. Run muh-disk pair NAME INVITATION first")
	}

	// Bound simultaneous requests. Report each response as it arrives so an
	// offline device cannot hold up the results from reachable devices.
	type result struct {
		peer   replica.Peer
		offers []replica.Offer
		err    error
	}
	queue := make(chan replica.Peer, len(peers))
	for _, p := range peers {
		queue <- p
	}
	close(queue)
	results := make(chan result)
	var wg sync.WaitGroup
	for range min(len(peers), 4) {
		wg.Go(func() {
			for p := range queue {
				if ctx.Err() != nil {
					return
				}
				request, cancel := context.WithTimeout(ctx, 12*time.Second)
				offers, err := lookup(request, p.ID)
				cancel()
				results <- result{p, offers, err}
			}
		})
	}
	go func() { wg.Wait(); close(results) }()
	var failed []error
	for r := range results {
		if r.err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", r.peer.Label(), r.err))
			continue
		}
		if len(r.offers) == 0 {
			fmt.Fprintf(warnings, "%s: no repositories shared with this device\n", r.peer.Label())
		}
		for _, o := range r.offers {
			if len(args) == 0 {
				fmt.Fprintf(out, "%s\t%s\t", r.peer.ID, r.peer.Label())
			}
			fmt.Fprintf(out, "%s\t%s\n", o.ID, o.Name)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(failed) == len(peers) {
		return errors.Join(failed...)
	}
	for _, err := range failed {
		fmt.Fprintln(warnings, err)
	}
	return nil
}
