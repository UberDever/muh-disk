package engine

import (
	"context"
	"strings"
	"testing"
)

func TestMIMECRUDAndBulkRulesShareStoredSettings(t *testing.T) {
	ctx := context.Background()
	e := testRepo(t, "mime")
	run := func(args ...string) string {
		t.Helper()
		out, err := e.Do(ctx, args...)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		return out
	}
	if got := run("mime", "list"); got != "image/*\nvideo/*\naudio/*\napplication/octet-stream" {
		t.Fatalf("new repo defaults %q", got)
	}
	run("repo", "rules", "--mime", "*/*")
	run("mime", "update", "*/*", "IMAGE/*")
	run("mime", "create", " text/plain ")
	if got := run("mime", "list"); got != "image/*\ntext/plain" {
		t.Fatal(got)
	}
	for _, args := range [][]string{
		{"mime", "create", "image/*"}, {"mime", "update", "image/*", "TEXT/PLAIN"},
		{"mime", "update", "video/*", "video/mp4"}, {"mime", "delete", "*/*"},
		{"mime", "create", "video/*,audio/*"}, {"mime", "update", "image/*", "*/png"},
		{"repo", "rules", "--min-bytes", "123", "--mime", "image/png,bad"},
		{"repo", "rules", "--mime", "image/png,IMAGE/PNG"},
	} {
		if _, err := e.Do(ctx, args...); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if got := run("mime", "list"); got != "image/*\ntext/plain" {
		t.Fatalf("failed edit changed list: %q", got)
	}
	if got := run("repo", "rules"); strings.Contains(got, "Minimum bytes: 123") {
		t.Fatal("failed bulk edit changed threshold")
	}
	run("repo", "rules", "--mime", "Audio/OGG, Video/*", "--min-bytes", "0")
	run("mime", "delete", "video/*")
	reopened, err := Open(e.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.Do(ctx, "mime", "list"); err != nil || got != "audio/ogg" {
		t.Fatalf("reopened %q %v", got, err)
	}
	run("mime", "delete", "audio/ogg")
	if got := run("mime", "list"); got != "" {
		t.Errorf("empty list %q", got)
	}
	run("repo", "rules", "--mime", "")
}

func TestNewDefaultDoesNotChangeExistingRepositories(t *testing.T) {
	e := testRepo(t, "existing")
	const old = "*/*"
	if err := e.update(func(s *record) { s.Rules.MIME = old }); err != nil {
		t.Fatal(err)
	}
	if err := Create(e.root, "name", e.view().Port); err != nil {
		t.Fatal(err)
	}
	existing, err := Open(e.root)
	if err != nil {
		t.Fatal(err)
	}
	defer existing.Close()
	if got := existing.view().Rules.MIME; got != old {
		t.Fatalf("existing repo reconfigured: %q", got)
	}
}
