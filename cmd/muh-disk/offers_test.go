//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestOffersNameAndFingerprint(t *testing.T) {
	peers := []replica.Peer{{Name: "phone", ID: "one"}, {Name: "tablet", ID: "two"}}
	for _, ref := range []string{"phone", "one"} {
		var out, warnings bytes.Buffer
		err := listOffers(t.Context(), peers, []string{ref}, func(ctx context.Context, id string) ([]replica.Offer, error) {
			if id != "one" {
				return nil, errors.New("queried wrong peer")
			}
			return []replica.Offer{{ID: "repo1", Name: "personal"}}, nil
		}, &out, &warnings)
		if err != nil || out.String() != "repo1\tpersonal\n" || warnings.Len() != 0 {
			t.Fatal(err, out.String(), warnings.String())
		}
	}
	peers[1].Name = "phone"
	for _, args := range [][]string{{"phone"}, {"unknown"}, {"phone", "extra"}} {
		if err := listOffers(t.Context(), peers, args, nil, io.Discard, io.Discard); err == nil {
			t.Fatal(args)
		}
	}
	if p, err := pairedDevice(peers, "two"); err != nil || p.ID != "two" {
		t.Fatal(p, err)
	}
	if err := listOffers(t.Context(), nil, nil, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("no devices")
	}
}

func TestOffersAllKeepsAvailableResults(t *testing.T) {
	peers := []replica.Peer{{Name: "phone", ID: "one", Address: "192.0.2.1:1234"}, {Name: "tablet", ID: "two", Address: "192.0.2.2:1234"}, {Name: "desktop", ID: "three", Address: "192.0.2.3:1234"}}
	offline := errors.New("unreachable")
	lookup := func(ctx context.Context, id string) ([]replica.Offer, error) {
		if _, ok := ctx.Deadline(); !ok {
			return nil, errors.New("no timeout")
		}
		switch id {
		case "one":
			return nil, offline
		case "two":
			return []replica.Offer{{ID: "repo1", Name: "personal"}}, nil
		default:
			return nil, nil
		}
	}
	var out, warnings bytes.Buffer
	err := listOffers(t.Context(), peers, nil, lookup, &out, &warnings)
	if err != nil || out.String() != "two\ttablet · 192.0.2.2:1234\trepo1\tpersonal\n" || !strings.Contains(warnings.String(), "phone · 192.0.2.1:1234: unreachable") || !strings.Contains(warnings.String(), "desktop · 192.0.2.3:1234: no repositories") {
		t.Fatal(err, out.String(), warnings.String())
	}
	if err := listOffers(t.Context(), peers[:1], nil, lookup, io.Discard, io.Discard); !errors.Is(err, offline) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := listOffers(ctx, peers, nil, lookup, io.Discard, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
