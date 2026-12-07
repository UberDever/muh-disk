//go:build linux

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLocalDaemonOwnsWorktree(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := filepath.Join(t.TempDir(), "repo")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	call := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(ctx, append([]string{"-C", root}, args...), &out, io.Discard)
		return out.String(), err
	}
	if _, err := call("repo", "create", "--port", strconv.Itoa(port)); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := call("daemon", "run"); result <- err }()
	for {
		if _, err := call("daemon", "status"); err == nil {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("daemon exited before startup: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	var reply bytes.Buffer
	if err := run(ctx, []string{"-C", alias, "daemon", "status"}, &reply, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.String(), fmt.Sprint(os.Getpid())) {
		t.Fatalf("daemon reply %q", reply.String())
	}
	if _, err := call("repo", "update", "laptop"); err != nil {
		t.Fatal(err)
	}
	if got, err := call("repo", "list"); got != root+"\n" || err != nil {
		t.Fatalf("list = %q, %v", got, err)
	}
	if _, err := call("repo", "delete"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := call("repo", "list"); got != "" || err != nil {
		t.Fatalf("list after detach = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestCreateRejectsExtraArgumentsBeforeWriting(t *testing.T) {
	root := t.TempDir()
	err := run(context.Background(), []string{"-C", root, "repo", "create", "wrong", "false"}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("unexpected success on second worktree path")
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatalf("unexpected files: %v (%v)", files, err)
	}
}

func TestMIMECommandsAndRetentionOnCreate(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := filepath.Join(t.TempDir(), "device")
	call := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"-C", root}, args...), &out, io.Discard)
		return strings.TrimSpace(out.String()), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := call(args...)
		if err != nil {
			t.Fatalf("%v: %s (%v)", args, out, err)
		}
		return out
	}
	must("repo", "create", "--original-ttl", "7d")
	if out := must("repo", "rules"); !strings.Contains(out, "7d") {
		t.Fatal(out)
	}
	const defaults = "image/*\nvideo/*\naudio/*\napplication/octet-stream"
	if out := must("mime", "list"); out != defaults {
		t.Fatalf("new-repo MIME rules = %q", out)
	}
	// Existing wildcard repositories keep that setting until explicitly reset.
	must("repo", "rules", "--mime", "*/*", "--min-bytes", "123")
	if _, err := call("mime", "defaults", "extra"); err == nil {
		t.Fatal("unexpected argument accepted")
	}
	must("mime", "defaults")
	if out := must("mime", "list"); out != defaults {
		t.Fatalf("defaults: %q", out)
	}
	if out := must("repo", "rules"); !strings.Contains(out, "Minimum bytes: 123") || !strings.Contains(out, "7d") {
		t.Fatalf("reset unrelated rules: %s", out)
	}
	must("repo", "rules", "--mime", "image/png")
	must("mime", "update", "image/png", "image/*")
	must("mime", "create", "audio/*")
	if out := must("mime", "list"); !strings.Contains(out, "image/*") || !strings.Contains(out, "audio/*") || strings.Contains(out, "*/*") {
		t.Fatal(out)
	}
	if _, err := call("mime", "update", "audio/*"); err == nil {
		t.Fatal("expected OLD and NEW")
	}
	must("mime", "delete", "audio/*")
	if out := must("mime", "list"); out != "image/*" {
		t.Fatal(out)
	}
	must("repo", "delete")
	must("repo", "create", "--original-ttl=full")
	if out := must("repo", "rules"); !strings.Contains(out, "7d") {
		t.Fatalf("re-enrolling replaced saved policy: %s", out)
	}
	if out := must("mime", "list"); out != "image/*" {
		t.Fatal("re-enrollment lost saved MIME rules")
	}
}
