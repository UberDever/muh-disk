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
		return replica.Peer{}, fmt.Errorf("unknown device %q. Run muh-disk peer list and use a name or fingerprint", ref)
	case 1:
		return match, nil
	default:
		return replica.Peer{}, fmt.Errorf("multiple devices named %q. Use a fingerprint from muh-disk peer list", ref)
	}
}

type offerLookup func(context.Context, string) ([]replica.Offer, error)

func listOffers(ctx context.Context, peers []replica.Peer, args []string, lookup offerLookup, out, warnings io.Writer) error {
	if len(args) > 1 {
		return errors.New("usage: muh-disk peer offers [NAME|ID]")
	}
	if len(args) == 1 {
		p, err := pairedDevice(peers, args[0])
		if err != nil {
			return err
		}
		peers = []replica.Peer{p}
	}
	if len(peers) == 0 {
		return errors.New("no paired devices. Run muh-disk peer pair NAME INVITATION first")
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
		counts := make(map[string]int)
		for _, o := range r.offers {
			counts[o.Name]++
		}
		for _, o := range r.offers {
			if len(args) == 0 {
				fmt.Fprintf(out, "%s\t", r.peer.Label())
			}
			fmt.Fprint(out, o.Name)
			if counts[o.Name] > 1 || o.Name == "" {
				fmt.Fprintf(out, "\tID %s", o.ID)
			}
			fmt.Fprintln(out)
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

func offeredRepo(offers []replica.Offer, ref string) (replica.Offer, error) {
	var match replica.Offer
	count := 0
	for _, o := range offers {
		if o.ID == ref {
			return o, nil
		}
		if ref != "" && o.Name == ref {
			match = o
			count++
		}
	}
	if count == 1 {
		return match, nil
	}
	if count > 1 {
		return replica.Offer{}, fmt.Errorf("multiple repositories named %q. Use the repository ID from muh-disk peer offers", ref)
	}
	return replica.Offer{}, fmt.Errorf("repository %q is not offered. Run muh-disk peer offers", ref)
}
