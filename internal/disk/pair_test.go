package disk

import (
	"bytes"
	"strings"
	"testing"
)

func TestPairEndpoint(t *testing.T) {
	for _, tc := range []struct {
		address string
		port    int
		host    string
	}{
		{"laptop", 0, "ssh://laptop"},
		{"u0_a123@192.168.1.2", 8022, "ssh://u0_a123@192.168.1.2:8022"},
		{"lee@2001:db8::1", 2222, "ssh://lee@[2001:db8::1]:2222"},
	} {
		u, err := pairHost(tc.address, tc.port)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/home/me/folder #1"
		host, path, err := Endpoint(u.String())
		if err != nil || host != tc.host || path != u.Path {
			t.Fatalf("endpoint %s %q %v", host, path, err)
		}
	}
	for _, s := range []string{"-proxy", "user@-host", "user@@host", "a\nb", "bad/host", "a@b@c"} {
		if _, err := pairHost(s, 0); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestRemoteWorktreeSelection(t *testing.T) {
	var menu bytes.Buffer
	one := []byte("repo\tL2ZpcnN0\n")
	if p, err := remoteWorktree(one, strings.NewReader(""), &menu); err != nil || p != "/first" || menu.Len() != 0 {
		t.Fatal(p, err)
	}
	two := append(one, []byte("repo\tL3NlY29uZA\n")...)
	if p, err := remoteWorktree(two, strings.NewReader("2\n"), &menu); err != nil || p != "/second" {
		t.Fatal(p, err)
	}
	for _, raw := range [][]byte{nil, []byte("repo\tcGxhaW4\n"), []byte("warning\n"), two} {
		if _, err := remoteWorktree(raw, strings.NewReader("0"), &menu); err == nil {
			t.Fatal("expected selection error")
		}
	}
}
