package catalog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"golang.org/x/sys/unix"
)

func TestPullRetentionUsesFinalPolicy(t *testing.T) {
	ctx := context.Background()
	for _, ttl := range []time.Duration{-1, time.Hour} {
		t.Run(ttl.String(), func(t *testing.T) {
			root, n := setup(t)
			data := []byte("existing photo")
			cid, err := content.Hash(ctx, bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			b := Blob{Path: "pulled.jpg", CID: cid, Size: int64(len(data))}
			if err = os.WriteFile(filepath.Join(root, b.Path), data, 0600); err != nil {
				t.Fatal(err)
			}
			if err = Install(ctx, root, b, n, nil); err != nil {
				t.Fatal(err)
			}
			if yes, err := wasReceived(root, b); err != nil || yes {
				t.Fatalf("download decided custody before finalization: %v %v", yes, err)
			}
			if ack, err := FinalizePull(ctx, root, b, n, n.ID(), ttl); err != nil || ack {
				t.Fatalf("temporary receipt: %v %v", ack, err)
			}
			first, err := readOrigin(root, b)
			if err != nil || first.Pulled || first.StagedAt.IsZero() {
				t.Fatalf("missing temporary stage: %+v %v", first, err)
			}
			if has, err := n.HasStage(cid); err != nil || !has {
				t.Fatalf("stage %v %v", has, err)
			}
			if ack, err := FinalizePull(ctx, root, b, n, n.ID(), ttl); err != nil || ack {
				t.Fatalf("retry: %v %v", ack, err)
			}
			second, err := readOrigin(root, b)
			if err != nil || !first.StagedAt.Equal(second.StagedAt) {
				t.Fatalf("timer extended: %+v %v", second, err)
			}
			if err = Expire(ctx, root, b, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(filepath.Join(root, b.Path)); !os.IsNotExist(err) {
				t.Fatalf("temporary copy survived expiry: %v", err)
			}
			// A new explicit pull can create a fresh local materialization from
			// this same device's retained CAR, without requiring the peer online.
			if err = Install(ctx, root, b, n, nil); err != nil {
				t.Fatal(err)
			}
			if ack, err := FinalizePull(ctx, root, b, n, n.ID(), ttl); err != nil || ack {
				t.Fatalf("second receipt: %v %v", ack, err)
			}
			reopened, err := readOrigin(root, b)
			if err != nil || !reopened.ExpiredAt.IsZero() || !reopened.StagedAt.After(first.StagedAt) {
				t.Fatalf("new generation reused expired timer %+v %v", reopened, err)
			}
			if err = n.DropStage(ctx, cid); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err = n.Write(ctx, cid, &buf, nil); err == nil {
				t.Fatal("temporary download leaked into the permanent block cache")
			}
			// TTL off at a later explicit finalization establishes permanent
			// custody and allows the engine to publish a receipt.
			if ack, err := FinalizePull(ctx, root, b, n, n.ID(), 0); err != nil || !ack {
				t.Fatalf("off receipt: %v %v", ack, err)
			}
			if err = Expire(ctx, root, b, time.Now()); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(root, b.Path)); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("promised file lost: %v", err)
			}
		})
	}
}

func TestHistoricalSelfReceiptRemainsProtectedWhenTTLEnabled(t *testing.T) {
	ctx := context.Background()
	root, n, f := staged(t)
	p, err := ACK(root, n.ID(), f.Blob)
	if err != nil {
		t.Fatal(err)
	}
	if err = gitstore.CommitOnly(root, "older receiver promise", []string{p}); err != nil {
		t.Fatal(err)
	}
	if ack, err := FinalizePull(ctx, root, f.Blob, n, n.ID(), time.Second); err != nil || ack {
		t.Fatalf("should preserve promise without new receipt: %v %v", ack, err)
	}
	current, err := readOrigin(root, f.Blob)
	if err != nil || !current.Pulled {
		t.Fatalf("lost prior permanent custody: %+v %v", current, err)
	}
	if err = n.DropStage(ctx, f.CID); err != nil {
		t.Fatal(err)
	}
	if err = Expire(ctx, root, f.Blob, time.Now()); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err = n.Write(ctx, f.CID, &buf, nil); err != nil || buf.String() != "original" {
		t.Fatalf("older receipt lost serving copy: %q, %v", buf.Bytes(), err)
	}
}

func TestRestorePendingAndLocalReaddGetIntendedClocks(t *testing.T) {
	ctx := context.Background()
	root, n, f := staged(t)
	if err := expireWithLease(ctx, root, f.Blob, time.Now(), func(*os.File) error { return unix.ENOSYS }); err != nil {
		t.Fatal(err)
	}
	files, err := LocalFiles(root)
	if err != nil || len(files) != 1 || !files[0].Expiring {
		t.Fatalf("missing in-progress expiry: %v %v", files, err)
	}
	if err = RestorePending(ctx, root, f.Blob); err != nil {
		t.Fatal(err)
	}
	restored, err := readOrigin(root, f.Blob)
	if err != nil || !restored.Moving.IsZero() || !restored.ExpiredAt.IsZero() || !restored.StagedAt.Equal(f.StagedAt) {
		t.Fatalf("policy rollback changed the clock: %+v %v", restored, err)
	}
	if err = Expire(ctx, root, f.Blob, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, f.Path), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Scan(ctx, root, n, nil); err != nil {
		t.Fatal(err)
	}
	again, err := readOrigin(root, f.Blob)
	if err != nil || !again.ExpiredAt.IsZero() || !again.StagedAt.After(f.StagedAt) {
		t.Fatalf("local re-add kept prior expiry: %+v %v", again, err)
	}
}
