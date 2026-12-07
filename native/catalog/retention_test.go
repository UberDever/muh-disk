package catalog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"golang.org/x/sys/unix"
)

func staged(t *testing.T) (string, *content.Node, LocalFile) {
	t.Helper()
	root, n := setup(t)
	if err := os.WriteFile(filepath.Join(root, "p.jpg"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	paths, err := Scan(context.Background(), root, n, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Stage(root, paths); err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Commit(root, "stage"); err != nil {
		t.Fatal(err)
	}
	files, err := LocalFiles(root)
	if err != nil || len(files) != 1 {
		t.Fatalf("origins %v %v", files, err)
	}
	return root, n, files[0]
}

func TestTTLReplacementAndOpenWriterSurvive(t *testing.T) {
	ctx := context.Background()
	root, _, b := staged(t)
	p := filepath.Join(root, b.Path)
	writer, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = Expire(ctx, root, b.Blob, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Write([]byte("edited")); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if raw, err := os.ReadFile(p); err != nil || !bytes.HasPrefix(raw, []byte("edited")) {
		t.Fatalf("open writer lost: %q, %v", raw, err)
	}
	q := filepath.Join(root, "replacement")
	if err = os.WriteFile(q, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(q, p); err != nil {
		t.Fatal(err)
	}
	if err = Expire(ctx, root, b.Blob, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(p); err != nil {
		t.Fatalf("removed a same-content replacement: %v", err)
	}
}

func TestFallbackTTLAndManualPull(t *testing.T) {
	ctx := context.Background()
	unsupported := func(*os.File) error { return unix.EOPNOTSUPP }
	for _, action := range []string{"complete", "pull", "edit", "edit-and-replace"} {
		t.Run(action, func(t *testing.T) {
			root, n, b := staged(t)
			p := filepath.Join(root, b.Path)
			q := filepath.Join(root, quarantine, qname(b.Blob))
			if err := expireWithLease(ctx, root, b.Blob, b.StagedAt, unsupported); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("visible original: %v", err)
			}
			if data, err := os.ReadFile(q); err != nil || string(data) != "original" {
				t.Fatalf("quarantine %q %v", data, err)
			}
			review, err := Changes(ctx, root, DefaultRules())
			if err != nil || len(review) != 0 {
				t.Fatalf("expiry suggested commit %v %v", review, err)
			}
			if _, err = Scan(ctx, root, n, []string{b.Path}); err == nil {
				t.Fatal("expiry could be submitted as a deletion")
			}
			switch action {
			case "pull":
				if err := VerifyAndInstall(ctx, root, b.Blob, n, nil); err != nil {
					t.Fatal(err)
				}
				if err := Expire(ctx, root, b.Blob, time.Now()); err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(p); err != nil || string(got) != "original" {
					t.Fatalf("manual pull %q %v", got, err)
				}
			case "complete":
				if err := expireWithLease(ctx, root, b.Blob, b.StagedAt.Add(time.Minute), unsupported); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(q); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("retained quarantine %v", err)
				}
				rec, err := readOrigin(root, b.Blob)
				if err != nil || rec.ExpiredAt.IsZero() {
					t.Fatalf("expiry marker %v %v", rec, err)
				}
			default:
				if err := os.WriteFile(q, []byte("later edit"), 0600); err != nil {
					t.Fatal(err)
				}
				if action == "edit-and-replace" {
					if err := os.WriteFile(p, []byte("user replacement"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				err := expireWithLease(ctx, root, b.Blob, b.StagedAt.Add(time.Minute), unsupported)
				target := p
				if action == "edit-and-replace" {
					if err == nil || !strings.Contains(err.Error(), q) {
						t.Fatalf("missing recovery location: %v", err)
					}
					if data, err := os.ReadFile(p); err != nil || string(data) != "user replacement" {
						t.Fatalf("replacement lost: %q %v", data, err)
					}
					target = q
				} else if err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(target); err != nil || string(data) != "later edit" {
					t.Fatalf("edit lost: %q %v", data, err)
				}
			}
		})
	}
}

func TestExplicitPullClearsTTLAndKeepsStageIndependent(t *testing.T) {
	ctx := context.Background()
	root, n, b := staged(t)
	if err := VerifyAndInstall(ctx, root, b.Blob, n, nil); err != nil {
		t.Fatal(err)
	}
	fs, err := LocalFiles(root)
	if err != nil || len(fs) != 1 || !fs[0].Pulled || fs[0].Released {
		t.Fatalf("receipt ownership %v %v", fs, err)
	}
	if err = n.DropStage(ctx, b.CID); err != nil {
		t.Fatal(err)
	}
	if err = MarkReleased(root, b.Blob); err != nil {
		t.Fatal(err)
	}
	if _, err = Scan(ctx, root, n, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := n.HasStage(b.CID); err != nil || ok {
		t.Fatalf("scan re-staged an acknowledged file: %v, %v", ok, err)
	}
	if err = Expire(ctx, root, b.Blob, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, b.Path)); err != nil || string(raw) != "original" {
		t.Fatalf("received file lost: %q %v", raw, err)
	}
	var output bytes.Buffer
	if err = n.Write(ctx, b.CID, &output, nil); err != nil || output.String() != "original" {
		t.Fatalf("receiver cache unavailable: %v", err)
	}
}

func TestLegacyCandidatesUseLocalBaselinesAndReceiverEvidence(t *testing.T) {
	root, n := setup(t)
	ctx := context.Background()
	var paths []string
	var src, recv Blob
	for _, p := range []string{"source.jpg", "received.jpg", "pending.jpg", "remote.jpg"} {
		b := makeBlob(t, n, p, []byte(p))
		raw, err := encode('b', b.Path, b.CID, strconv.FormatInt(b.Size, 10))
		if err != nil {
			t.Fatal(err)
		}
		ptr := path.Join(pointers, key(p))
		if err := putRecord(root, ptr, raw); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, ptr)
		if p != "remote.jpg" {
			if err := remember(root, b); err != nil {
				t.Fatal(err)
			}
		}
		switch p {
		case "source.jpg":
			src = b
		case "received.jpg":
			recv = b
		}
	}
	ack, err := ACK(root, "receiver", recv)
	if err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Stage(root, append(paths, ack)); err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Commit(root, "legacy evidence"); err != nil {
		t.Fatal(err)
	}
	candidates, keep, err := LegacyCandidates(root, "receiver", map[string]bool{"pending.jpg": true})
	if err != nil || len(candidates) != 1 || candidates[0] != src || len(keep) != 3 {
		t.Fatalf("candidates %v protected %v err %v", candidates, keep, err)
	}
	now := time.Now().UTC()
	if err = AdoptStage(root, src, now); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, src.Path), []byte(src.Path), 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := IsOriginal(root, src); err != nil || ok {
		t.Fatalf("migration claimed a later local file: %v %v", ok, err)
	}
	if err = Expire(ctx, root, src, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = AdoptStage(root, src, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	s, err := readOrigin(root, src)
	if err != nil || !s.StagedAt.Equal(now) {
		t.Fatalf("stage timestamp changed on retry: %+v %v", s, err)
	}
}

func TestFreshPullFromSourceStageLeavesReceiverCache(t *testing.T) {
	root, n, b := staged(t)
	ctx := context.Background()
	if err := Expire(ctx, root, b.Blob, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := VerifyAndInstall(ctx, root, b.Blob, n, nil); err != nil {
		t.Fatal(err)
	}
	if err := n.DropStage(ctx, b.CID); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := n.Write(ctx, b.CID, &buf, nil); err != nil || buf.String() != "original" {
		t.Fatalf("self-pull lost receiver blocks: %v", err)
	}
}
