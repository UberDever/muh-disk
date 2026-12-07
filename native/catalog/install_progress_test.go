package catalog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestInstallProgressAcrossBlocks(t *testing.T) {
	root, node := setup(t)
	defer node.Close()
	data := append(bytes.Repeat([]byte{1}, 256<<10), bytes.Repeat([]byte{2}, (256<<10)+73)...)
	b := makeBlob(t, node, "photo.jpg", data)
	dst := filepath.Join(root, b.Path)

	for _, interrupt := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		var phases []string
		var bytesDone int64
		var sawPartial bool
		err := InstallWithProgress(ctx, root, b, node, nil, func(phase string, done int64) {
			if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("published destination during %s: %v", phase, err)
			}
			if len(phases) == 0 || phase != phases[len(phases)-1] {
				phases = append(phases, phase)
				if phase == "receiving" && done != 0 {
					t.Errorf("initial receiving count %d", done)
				}
			}
			switch phase {
			case "checking":
				if done != 0 {
					t.Errorf("checking reported %d bytes", done)
				}
			case "receiving":
				if done < bytesDone || done > b.Size {
					t.Errorf("received bytes moved from %d to %d of %d", bytesDone, done, b.Size)
				}
				sawPartial = sawPartial || done > 0 && done < b.Size
				bytesDone = done
			case "verifying":
				if done != b.Size || bytesDone != b.Size {
					t.Errorf("verification reported %d after receiving %d of %d", done, bytesDone, b.Size)
				}
				if interrupt {
					cancel()
				}
			}
		})
		cancel()
		if !sawPartial || !slices.Equal(phases, []string{"checking", "receiving", "verifying"}) {
			t.Fatalf("partial progress %t, phases %v", sawPartial, phases)
		}
		if interrupt {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel during verification: %v", err)
			}
			if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("incomplete verification published file: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("final file differs (%d bytes): %v", len(got), err)
		}
	}
}

func TestCountReportsOnlyThisPublication(t *testing.T) {
	root, node := setup(t)
	ctx := t.Context()
	data := []byte("identical bytes")
	b := makeBlob(t, node, "photo.jpg", data)
	dst := filepath.Join(root, b.Path)
	wonRace := false
	created, err := InstallCounted(ctx, root, b, node, nil, func(phase string, n int64) {
		if phase == "verifying" {
			if err := os.WriteFile(dst, data, 0600); err != nil {
				t.Fatal(err)
			}
			wonRace = true
		}
	})
	if !wonRace || err != nil || created {
		t.Fatalf("concurrent publisher: created %t, %v", created, err)
	}
	created, err = InstallCounted(ctx, root, b, nil, nil, nil)
	if err != nil || created {
		t.Fatalf("matching offline copy: created %t, %v", created, err)
	}
	if err = os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	created, err = InstallCounted(ctx, root, b, node, nil, nil)
	if err != nil || !created {
		t.Fatalf("fresh destination: created %t, %v", created, err)
	}
	if err = os.WriteFile(dst, []byte("different file"), 0600); err != nil {
		t.Fatal(err)
	}
	created, err = InstallCounted(ctx, root, b, node, nil, nil)
	if !errors.Is(err, ErrDestinationOccupied) || created {
		t.Fatalf("occupied: created %t, %v", created, err)
	}
}
