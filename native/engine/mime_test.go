package engine

import (
	"context"
	"strings"
	"testing"
)

func TestMIMECRUDAndBulkRulesShareStoredSettings(t *testing.T) {
	ctx := context.Background()
	e := testRepo(t, "mime")
	if got := testCommand(t, ctx, e, "mime", "list"); got != "image/*\nvideo/*\naudio/*\napplication/octet-stream" {
		t.Fatalf("new repo defaults %q", got)
	}
	testCommand(t, ctx, e, "repo", "rules", "--mime", "*/*")
	testCommand(t, ctx, e, "mime", "update", "*/*", "IMAGE/*")
	testCommand(t, ctx, e, "mime", "create", " text/plain ")
	if got := testCommand(t, ctx, e, "mime", "list"); got != "image/*\ntext/plain" {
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
	if got := testCommand(t, ctx, e, "mime", "list"); got != "image/*\ntext/plain" {
		t.Fatalf("failed edit changed list: %q", got)
	}
	if got := testCommand(t, ctx, e, "repo", "rules"); strings.Contains(got, "Minimum bytes: 123") {
		t.Fatal("failed bulk edit changed threshold")
	}
	testCommand(t, ctx, e, "repo", "rules", "--mime", "Audio/OGG, Video/*", "--min-bytes", "0")
	testCommand(t, ctx, e, "mime", "delete", "video/*")
	reopened := openTestRepo(t, e.root)
	defer reopened.Close()
	if got, err := reopened.Do(ctx, "mime", "list"); err != nil || got != "audio/ogg" {
		t.Fatalf("reopened %q %v", got, err)
	}
	testCommand(t, ctx, e, "mime", "delete", "audio/ogg")
	if got := testCommand(t, ctx, e, "mime", "list"); got != "" {
		t.Errorf("empty list %q", got)
	}
	testCommand(t, ctx, e, "repo", "rules", "--mime", "")
}

func TestNewDefaultDoesNotChangeExistingRepositories(t *testing.T) {
	e := testRepo(t, "existing")
	const old = "*/*"
	check(t, e.update(func(s *record) { s.Rules.MIME = old }))
	check(t, Create(e.root, "name", e.view().Port))
	existing := openTestRepo(t, e.root)
	defer existing.Close()
	if got := existing.view().Rules.MIME; got != old {
		t.Fatalf("existing repo reconfigured: %q", got)
	}
}
