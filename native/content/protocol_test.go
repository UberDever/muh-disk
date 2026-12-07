package content

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	"github.com/ipfs/go-cid"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testNode(t *testing.T, dir string) *Node {
	t.Helper()
	n, err := Open(dir)
	check(t, err)
	t.Cleanup(n.Close)
	return n
}

func serveNode(t *testing.T, n *Node, h Hooks) Peer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx, ln, h) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return Peer{Address: ln.Addr().String(), ID: n.ID()}
}

func servePaired(t *testing.T, server, client *Node) Peer {
	t.Helper()
	return serveNode(t, server, Hooks{
		Allow:    func(id string) bool { return id == client.ID() },
		Head:     func(context.Context) (Tip, error) { return Tip{}, nil },
		Announce: func(context.Context, string, Tip) error { return nil },
	})
}

func blockPayload(values ...byte) []byte {
	var data []byte
	for _, value := range values {
		data = append(data, bytes.Repeat([]byte{value}, chunkSize)...)
	}
	return data
}

// Lose the final block first. Once the receiver has saved its partial download,
// restore that block and remove the first so only a real resume can succeed.
func interruptProvider(t *testing.T, src *Node, data []byte) (first, last cid.Cid, resume func()) {
	t.Helper()
	lastBytes := data[len(data)-chunkSize:]
	first, last = rawCID(t, data[:chunkSize]), rawCID(t, lastBytes)
	check(t, os.Remove(src.blockPath(last)))
	return first, last, func() {
		t.Helper()
		check(t, src.keepBlock(last, lastBytes))
		check(t, os.Remove(src.blockPath(first)))
	}
}

func TestPinnedPeersResumeVerifiedUnixFSBlocks(t *testing.T) {
	ctx := context.Background()
	src := testNode(t, t.TempDir())
	dstDir := t.TempDir()
	dst := testNode(t, dstDir)
	data := blockPayload(1, 2, 3, 4)
	root := cached(t, src, data)
	peer := servePaired(t, src, dst)
	got, err := Probe(ctx, peer.Address)
	if err != nil || got != peer.ID {
		t.Fatalf("probe %s: %v", got, err)
	}
	other := testNode(t, t.TempDir())
	if _, err := other.Head(ctx, peer); err == nil {
		t.Fatal("unpaired peer could access repository")
	}
	wrong := Peer{Address: peer.Address, ID: other.ID()}
	if _, err := dst.Head(ctx, wrong); err == nil {
		t.Fatal("server key mismatch accepted")
	}

	first, last, resume := interruptProvider(t, src, data)
	if err = dst.Write(ctx, root, io.Discard, []Peer{peer}); err == nil {
		t.Fatal("pull succeeded despite missing final block")
	}
	if _, err := dst.localBlock(last); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receiver should still lack the final block: %v", err)
	}
	if _, err := dst.localBlock(first); err != nil {
		t.Fatal("first block wasn't retained:", err)
	}
	resume()
	reopened := testNode(t, dstDir)
	if reopened.ID() != dst.ID() {
		t.Fatal("identity changed on restart")
	}
	var received bytes.Buffer
	check(t, reopened.Write(ctx, root, &received, []Peer{peer}))
	if !bytes.Equal(received.Bytes(), data) {
		t.Fatal("resumed file differs")
	}
}

func TestCorruptPeerBlockIsNotCached(t *testing.T) {
	dst := testNode(t, t.TempDir())
	id := rawCID(t, []byte("expected bytes"))
	peer := scriptedPeer(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "modified bytes")
	})
	err := dst.Write(t.Context(), id.String(), io.Discard, []Peer{peer})
	if !errors.Is(err, errCorrupt) {
		t.Fatalf("corrupt peer response: %v", err)
	}
	if _, err := os.Stat(dst.blockPath(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt peer block entered cache: %v", err)
	}
}

func TestAnnouncePushesPackWithoutReturnConnection(t *testing.T) {
	ctx := context.Background()
	src := testNode(t, t.TempDir())
	dst := testNode(t, t.TempDir())
	data := []byte(strings.Repeat("metadata", 100001))
	pack := cached(t, src, data)
	tip := Tip{Commit: strings.Repeat("b", 40), CID: pack}
	received := make(chan Tip, 1)
	peer := serveNode(t, dst, Hooks{
		Allow: func(id string) bool { return id == src.ID() },
		Head:  func(context.Context) (Tip, error) { return Tip{}, nil },
		Announce: func(ctx context.Context, id string, tip Tip) error {
			if id != src.ID() {
				return errors.New("wrong publishing peer")
			}
			if err := dst.Write(ctx, tip.CID, io.Discard, nil); err != nil {
				return err
			}
			received <- tip
			return nil
		},
	})
	check(t, src.Announce(ctx, peer, tip))
	if got := <-received; got != tip {
		t.Fatalf("received tip %#v", got)
	}
	var out bytes.Buffer
	if err := dst.Write(ctx, tip.CID, &out, nil); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("pack missing locally: %v", err)
	}
}

func TestMetadataPeerFormatGate(t *testing.T) {
	src, dst := testNode(t, t.TempDir()), testNode(t, t.TempDir())
	peer := servePaired(t, dst, src)
	client, err := src.client(t.Context(), peer)
	check(t, err)
	for _, test := range []struct {
		version string
		want    int
	}{{"", 409}, {"1", 409}, {"2", 200}, {"3", 409}} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+peer.Address+"/muh-disk/v1/head", nil)
		check(t, err)
		if test.version != "" {
			req.Header.Set(metadataformat.HTTPHeader, test.version)
		}
		resp, err := client.Do(req)
		check(t, err)
		resp.Body.Close()
		if resp.StatusCode != test.want || resp.Header.Get(metadataformat.HTTPHeader) != "2" {
			t.Fatalf("peer format %q: %s %v", test.version, resp.Status, resp.Header)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", "https://"+peer.Address+"/muh-disk/v1/publish", nil)
	check(t, err)
	req.Header.Set(metadataformat.HTTPHeader, "1")
	resp, err := client.Do(req)
	check(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("incompatible publish: %s", resp.Status)
	}
}
