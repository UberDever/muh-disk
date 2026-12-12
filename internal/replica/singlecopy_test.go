package replica

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func noPayloadCache(t *testing.T, r *Repo) {
	t.Helper()
	for _, dir := range []string{"files", "blocks"} {
		if _, err := os.Stat(filepath.Join(r.store, dir)); !os.IsNotExist(err) {
			t.Errorf("shared repository created %s, stat: %v", dir, err)
		}
	}
}

func TestSharedSingleCopyAndRelayAfterRestart(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	chunk := strings.Repeat("x", chunkSize)
	data := chunk + chunk + "tail"
	putFile(t, a, "photo.jpg", data)
	putFile(t, a, "copy.jpg", data)
	putFile(t, a, "empty.jpg", "")
	must(t, a.StageAll())
	noPayloadCache(t, a)
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	noPayloadCache(t, b)
	wantFile(t, b, "empty.jpg", "")
	b.Close()
	relay, err := OpenFolder(b.Root, b.Folder, &Journal{})
	must(t, err)
	defer relay.Close()
	// Both copies have changed at the first offset. The second offset in
	// one remaining visible file still contains the original chunk.
	putFile(t, relay, "photo.jpg", strings.Repeat("y", chunkSize)+chunk+"tail")
	putFile(t, relay, "copy.jpg", "gone")
	c := sharedTest(t)
	pc, pr := peerFor(c), peerFor(relay)
	must(t, c.Peer(pr, false))
	must(t, relay.Peer(pc, false))
	must(t, c.Sync([]Peer{pr}))
	waitComplete(t, c)
	wantFile(t, c, "photo.jpg", data)
	wantFile(t, c, "copy.jpg", data)
	noPayloadCache(t, c)
}

func TestSharedRejectsMissingStagedBytes(t *testing.T) {
	for _, action := range []string{"Stage all", "Add"} {
		t.Run(action, func(t *testing.T) {
			a, b := sharedTest(t), sharedTest(t)
			putFile(t, a, "photo.jpg", "stage")
			if action == "Stage all" {
				must(t, a.StageAll())
			} else {
				must(t, a.FileAction("photo.jpg", "Add"))
			}
			putFile(t, a, "photo.jpg", "edits") // same size
			if err := a.CommitSync(nil); err == nil || !strings.Contains(err.Error(), "photo.jpg") {
				t.Fatalf("commit with missing staged content: %v", err)
			}
			var dst bytes.Buffer
			if err := a.Read("photo.jpg", &dst); err == nil || dst.Len() != 0 {
				t.Fatalf("read returned obsolete bytes: %v %q", err, dst.Bytes())
			}
			if head, _ := a.Heads(); head != "" || a.StagedCount() != 1 {
				t.Fatalf("commit changed review or HEAD (%s, %d)", head, a.StagedCount())
			}
			must(t, a.Peer(peerFor(b), false))
			must(t, b.Peer(peerFor(a), false))
			if _, _, err := b.request(b.ctx, peerFor(a), "GET", "/ipfs/"+blockID([]byte("stage")), "", nil, chunkSize); err == nil || !strings.Contains(err.Error(), "404") {
				t.Fatalf("obsolete CID request: %v", err)
			}
		})
	}
}

func holdChunk(t *testing.T, a, b *Repo, id string) (<-chan struct{}, func()) {
	t.Helper()
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	blocked, release := make(chan struct{}, 1), make(chan struct{})
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if strings.HasSuffix(q.URL.Path, id) {
			select {
			case blocked <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-q.Context().Done():
				return
			}
		}
		raw, _, err := b.request(q.Context(), pa, q.Method, q.URL.Path, "", nil, 8<<20)
		if err != nil {
			http.Error(w, err.Error(), 404)
			return
		}
		w.Write(raw)
	}))
	proxy.TLS = &tls.Config{Certificates: []tls.Certificate{a.cert}, MinVersion: tls.VersionTLS13}
	proxy.StartTLS()
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { resume(); proxy.Close() })
	from := pa
	from.Address = proxy.Listener.Addr().String()
	must(t, b.Peer(from, false))
	return blocked, resume
}

func awaitChunk(t *testing.T, blocked <-chan struct{}) {
	t.Helper()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not request the final chunk")
	}
}

func TestSharedDownloadProtectsOutsideEdit(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pb := peerFor(b)
	data := strings.Repeat("a", chunkSize) + "last part"
	blocked, release := holdChunk(t, a, b, blockID([]byte("last part")))
	putFile(t, a, "nested/photo.jpg", data)
	putFile(t, b, "nested/photo.jpg.tmp", "owner")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{pb}))
	awaitChunk(t, blocked)
	files, err := os.ReadDir(filepath.Join(b.Folder, "nested"))
	must(t, err)
	if len(files) != 2 {
		t.Fatalf("wanted owner file and sibling transfer temp, got %v", files)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".tmp") {
			t.Errorf("unverified file at %q", f.Name())
		}
	}
	rows, err := b.Browse("nested")
	must(t, err)
	if len(rows) != 2 {
		t.Fatalf("Browse exposed an unfinished download: %v", rows)
	}
	must(t, b.StageAll())
	if b.StagedCount() != 1 {
		t.Fatalf("staged transfer data: %d", b.StagedCount())
	}
	putFile(t, b, "nested/photo.jpg", strings.Repeat("z", len(data)))
	release()
	for until := time.Now().Add(6 * time.Second); ; {
		jobs := b.Transfers()
		if len(jobs) == 1 && jobs[0].State == "Failed" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("external change was not reported: %v", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantFile(t, b, "nested/photo.jpg.tmp", "owner")
	wantFile(t, b, "nested/photo.jpg", strings.Repeat("z", len(data)))
	if head, old := b.Heads(); head == old {
		t.Fatal("checkpoint advanced over missing required bytes")
	}
	files, err = os.ReadDir(filepath.Join(b.Folder, "nested"))
	must(t, err)
	if len(files) != 2 {
		t.Fatalf("transfer left a temporary payload: %v", files)
	}
	noPayloadCache(t, b)
}

func TestSharedDownloadRechecksSupersededTarget(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	blocked, release := holdChunk(t, a, b, blockID([]byte("tail")))
	p := "album/photo.jpg"
	putFile(t, a, p, strings.Repeat("a", chunkSize)+"tail")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	awaitChunk(t, blocked)
	putFile(t, a, p, "replacement")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	release()
	waitComplete(t, b)
	wantFile(t, b, p, "replacement")
	noPayloadCache(t, b)
}

func TestSharedDownloadVerifiesTemporaryFile(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	blocked, release := holdChunk(t, a, b, blockID([]byte("tail")))
	p := "album/photo.jpg"
	putFile(t, a, p, strings.Repeat("a", chunkSize)+"tail")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	awaitChunk(t, blocked)
	files, err := os.ReadDir(filepath.Join(b.Folder, "album"))
	must(t, err)
	if len(files) != 1 || !transferTempName(files[0].Name()) {
		t.Fatalf("temporary file: %v", files)
	}
	f, err := os.OpenFile(filepath.Join(b.Folder, "album", files[0].Name()), os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteAt([]byte("x"), 0)
	must(t, err)
	must(t, f.Close())
	release()
	for until := time.Now().Add(4 * time.Second); ; {
		for _, e := range b.log.Events(b.Root, 100) {
			if strings.Contains(e.Message, "temporary file verification failed") {
				b.Control([]string{p}, false)
				if _, err := os.Stat(filepath.Join(b.Folder, p)); !os.IsNotExist(err) {
					t.Fatalf("installed corrupt file: %v", err)
				}
				if h, o := b.Heads(); h == o {
					t.Fatal("advanced past corrupt temporary file")
				}
				return
			}
		}
		if time.Now().After(until) {
			t.Fatalf("failed to report corrupt temporary file: %v", b.log.Events(b.Root, 12))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSharedMissingSourceReportsPathAndHash(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	must(t, a.Peer(peerFor(b), false))
	must(t, b.Peer(peerFor(a), false))
	p := "photo.jpg"
	putFile(t, a, p, "published")
	must(t, a.StageAll())
	must(t, a.CommitSync(nil))
	waitComplete(t, a)
	putFile(t, a, p, "new bytes")
	must(t, a.Sync([]Peer{peerFor(b)}))
	for until := time.Now().Add(7 * time.Second); ; {
		jobs := b.Transfers()
		if len(jobs) == 1 && jobs[0].State == "Failed" {
			if !strings.Contains(jobs[0].Error, p) || !strings.Contains(jobs[0].Error, digest([]byte("published"))) {
				t.Fatal(jobs[0].Error)
			}
			break
		}
		if time.Now().After(until) {
			t.Fatalf("missing source was not reported: %v", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSharedCheckpointRevalidatesUnchangedPhoto(t *testing.T) {
	r := sharedTest(t)
	p := "phone.jpg"
	putFile(t, r, p, "first")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	previous, _ := r.Heads()
	putFile(t, r, p, "other")
	putFile(t, r, "note.md", "next")
	must(t, r.FileAction("note.md", "Add"))
	must(t, r.CommitSync(nil))
	must(t, r.checkoutFiles())
	if head, old := r.Heads(); head == previous || old != previous {
		t.Fatalf("advanced despite missing original photo: head %s checkpoint %s", head, old)
	}
	putFile(t, r, p, "first")
	must(t, r.Sync(nil))
	waitComplete(t, r)
}

func TestSharedPreviewFourWholeFileMigration(t *testing.T) {
	state, folder := t.TempDir(), t.TempDir()
	private, err := Open(state, "old", &Journal{})
	must(t, err)
	p := "original.jpg"
	content := "preview four"
	node, _, err := (mimePolicy{}).describeBlob(p, strings.NewReader(content), "")
	must(t, err)
	legacyJSON, err := json.Marshal(node)
	must(t, err)
	legacyNode := append([]byte(oldNodePrefix), legacyJSON...)
	private.mu.Lock()
	err = private.db.Commit(map[string]*[]byte{p: &legacyNode}, "old phone")
	private.mu.Unlock()
	must(t, err)
	cache := filepath.Join(state, "files", node.SHA256)
	must(t, os.WriteFile(cache, []byte(content), 0600))
	private.Close()
	r, err := OpenFolder(state, folder, &Journal{})
	must(t, err)
	defer r.Close()
	waitComplete(t, r)
	wantFile(t, r, p, content)
	noPayloadCache(t, r)
	putFile(t, r, p, "owner's change")
	var got bytes.Buffer
	must(t, r.Read(p, &got))
	if got.String() != content {
		t.Fatal(got.String())
	}
	chunk, err := r.localBlock(blockID([]byte(content)), chunkSize)
	must(t, err)
	if string(chunk) != content {
		t.Fatal("could not serve legacy sole copy")
	}
	if b, err := os.ReadFile(cache); err != nil || string(b) != content {
		t.Fatalf("lost legacy file: %v", err)
	}
}
