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
	"golang.org/x/sys/unix"
)

func staged(t *testing.T) (string, *content.Node, LocalFile) {
	t.Helper()
	root, n := setup(t)
	writeText(t, root, "p.jpg", "original")
	paths, err := Scan(context.Background(), root, n, nil)
	check(t, err)
	stageAndCommit(t, root, paths, "stage")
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
	check(t, err)
	check(t, Expire(ctx, root, b.Blob, time.Now()))
	if _, err = writer.Write([]byte("edited")); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if raw, err := os.ReadFile(p); err != nil || !bytes.HasPrefix(raw, []byte("edited")) {
		t.Fatalf("open writer lost: %q, %v", raw, err)
	}
	q := filepath.Join(root, "replacement")
	writeFile(t, q, []byte("original"))
	check(t, os.Rename(q, p))
	check(t, Expire(ctx, root, b.Blob, time.Now()))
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
			check(t, expireWithLease(ctx, root, b.Blob, b.StagedAt, unsupported))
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
				check(t, VerifyAndInstall(ctx, root, b.Blob, n, nil))
				check(t, Expire(ctx, root, b.Blob, time.Now()))
				if got, err := os.ReadFile(p); err != nil || string(got) != "original" {
					t.Fatalf("manual pull %q %v", got, err)
				}
			case "complete":
				check(t, expireWithLease(ctx, root, b.Blob, b.StagedAt.Add(time.Minute), unsupported))
				if _, err := os.Stat(q); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("retained quarantine %v", err)
				}
				rec, err := readOrigin(root, b.Blob)
				if err != nil || rec.ExpiredAt.IsZero() {
					t.Fatalf("expiry marker %v %v", rec, err)
				}
			default:
				writeFile(t, q, []byte("later edit"))
				if action == "edit-and-replace" {
					writeFile(t, p, []byte("user replacement"))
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
	check(t, VerifyAndInstall(ctx, root, b.Blob, n, nil))
	fs, err := LocalFiles(root)
	if err != nil || len(fs) != 1 || !fs[0].Pulled || fs[0].Released {
		t.Fatalf("receipt ownership %v %v", fs, err)
	}
	check(t, n.DropStage(ctx, b.CID))
	check(t, MarkReleased(root, b.Blob))
	if _, err = Scan(ctx, root, n, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := n.HasStage(b.CID); err != nil || ok {
		t.Fatalf("scan re-staged an acknowledged file: %v, %v", ok, err)
	}
	check(t, Expire(ctx, root, b.Blob, time.Now().Add(24*time.Hour)))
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
		check(t, err)
		ptr := path.Join(pointers, key(p))
		check(t, putRecord(root, ptr, raw))
		paths = append(paths, ptr)
		if p != "remote.jpg" {
			check(t, remember(root, b))
		}
		switch p {
		case "source.jpg":
			src = b
		case "received.jpg":
			recv = b
		}
	}
	ack, err := ACK(root, "receiver", recv)
	check(t, err)
	stageAndCommit(t, root, append(paths, ack), "legacy evidence")
	candidates, keep, err := LegacyCandidates(root, "receiver", map[string]bool{"pending.jpg": true})
	if err != nil || len(candidates) != 1 || candidates[0] != src || len(keep) != 3 {
		t.Fatalf("candidates %v protected %v err %v", candidates, keep, err)
	}
	now := time.Now().UTC()
	check(t, AdoptStage(root, src, now))
	writeText(t, root, src.Path, src.Path)
	if ok, err := IsOriginal(root, src); err != nil || ok {
		t.Fatalf("migration claimed a later local file: %v %v", ok, err)
	}
	check(t, Expire(ctx, root, src, now.Add(time.Hour)))
	check(t, AdoptStage(root, src, now.Add(time.Hour)))
	s, err := readOrigin(root, src)
	if err != nil || !s.StagedAt.Equal(now) {
		t.Fatalf("stage timestamp changed on retry: %+v %v", s, err)
	}
}

func TestFreshPullFromSourceStageLeavesReceiverCache(t *testing.T) {
	root, n, b := staged(t)
	ctx := context.Background()
	check(t, Expire(ctx, root, b.Blob, time.Now()))
	check(t, VerifyAndInstall(ctx, root, b.Blob, n, nil))
	check(t, n.DropStage(ctx, b.CID))
	var buf bytes.Buffer
	if err := n.Write(ctx, b.CID, &buf, nil); err != nil || buf.String() != "original" {
		t.Fatalf("self-pull lost receiver blocks: %v", err)
	}
}
