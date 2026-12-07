package content

import (
	"bytes"
	"context"
	"errors"
	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/ipfs/go-cid"
)

func testNode(t *testing.T, dir string) *Node {
	t.Helper()
	n, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	return n
}

func serveNode(t *testing.T, n *Node, h Hooks) Peer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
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

func noopAnnounce(context.Context, string, Tip) error { return nil }

func TestPinnedPeersResumeVerifiedUnixFSBlocks(t *testing.T) {
	ctx := context.Background()
	src := testNode(t, t.TempDir())
	dstDir := t.TempDir()
	dst := testNode(t, dstDir)
	data := make([]byte, 0, 4*chunkSize)
	for i := range 4 {
		data = append(data, bytes.Repeat([]byte{byte(i + 1)}, chunkSize)...)
	}
	root, err := src.Add(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	peer := serveNode(t, src, Hooks{
		Allow:    func(id string) bool { return id == dst.ID() },
		Head:     func(context.Context) (Tip, error) { return Tip{}, nil },
		Announce: noopAnnounce,
	})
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

	// The provider loses the final block halfway through delivery.
	key, err := Hash(ctx, bytes.NewReader(data[len(data)-chunkSize:]))
	if err != nil {
		t.Fatal(err)
	}
	last, _ := cid.Decode(key)
	if err = os.Remove(src.blockPath(last)); err != nil {
		t.Fatal(err)
	}
	if err = dst.Write(ctx, root, io.Discard, []Peer{peer}); err == nil {
		t.Fatal("pull succeeded despite missing final block")
	}
	if _, err := dst.localBlock(last); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receiver should still lack the final block: %v", err)
	}
	first, err := Hash(ctx, bytes.NewReader(data[:chunkSize]))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := cid.Decode(first)
	if _, err := dst.localBlock(id); err != nil {
		t.Fatal("first block wasn't retained:", err)
	}
	// The provider recovers the last block and loses its first block. The
	// reopened client must combine its verified local copy with new bytes.
	if err := src.keepBlock(last, data[len(data)-chunkSize:]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src.blockPath(id)); err != nil {
		t.Fatal(err)
	}
	reopened := testNode(t, dstDir)
	if reopened.ID() != dst.ID() {
		t.Fatal("identity changed on restart")
	}
	var received bytes.Buffer
	if err := reopened.Write(ctx, root, &received, []Peer{peer}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received.Bytes(), data) {
		t.Fatal("resumed file differs")
	}
}

func TestAnnouncePushesPackWithoutReturnConnection(t *testing.T) {
	ctx := context.Background()
	src := testNode(t, t.TempDir())
	dst := testNode(t, t.TempDir())
	data := []byte(strings.Repeat("metadata", 100001))
	pack, err := src.Add(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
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
	if err := src.Announce(ctx, peer, tip); err != nil {
		t.Fatal(err)
	}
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
	peer := serveNode(t, dst, Hooks{Allow: func(id string) bool { return id == src.ID() }, Head: func(context.Context) (Tip, error) { return Tip{}, nil }, Announce: noopAnnounce})
	client, err := src.client(t.Context(), peer)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		version string
		want    int
	}{{"", 409}, {"1", 409}, {"2", 200}, {"3", 409}} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+peer.Address+"/muh-disk/v1/head", nil)
		if err != nil {
			t.Fatal(err)
		}
		if test.version != "" {
			req.Header.Set(metadataformat.HTTPHeader, test.version)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != test.want || resp.Header.Get(metadataformat.HTTPHeader) != "2" {
			t.Fatalf("peer format %q: %s %v", test.version, resp.Status, resp.Header)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", "https://"+peer.Address+"/muh-disk/v1/publish", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(metadataformat.HTTPHeader, "1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("incompatible publish: %s", resp.Status)
	}
}
