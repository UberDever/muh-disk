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

func TestCommandOverviews(t *testing.T) {
	show := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(t.Context(), args, &out, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	for _, group := range []string{"peer", "blob", "job"} {
		if nested := show("repo", group); nested != show(group) || nested != show("help", "repo", group) || !strings.Contains(nested, "repo "+group+" COMMAND") {
			t.Fatalf("inconsistent repository help for %s: %s", group, nested)
		}
	}
	if v := show("--version"); v != show("version") || !strings.Contains(show("--help"), strings.TrimSpace(v)) {
		t.Fatalf("inconsistent version %q", v)
	}
	short := show("repo")
	for _, action := range []string{"repo create", "repo list", "repo delete", "muh-disk -C ~/work repo status", "repo commit", "repo sync", "blob pull", "repo --help"} {
		if !strings.Contains(short, action) {
			t.Fatalf("repo overview omitted %q: %s", action, short)
		}
	}
	full := show("repo", "--help")
	if full != show("help", "repo") || full != show("repo", "-h") {
		t.Fatal("repo help forms disagree")
	}
	if strings.Contains(short, "repo reset") || strings.Contains(short, "repo push") || len(short) >= len(full) {
		t.Fatalf("everyday repo help includes advanced commands: %s", short)
	}
	for _, cmd := range commands {
		if cmd.name != "repo job retry" && strings.HasPrefix(cmd.name, "repo ") && !strings.Contains(full, cmd.name+" ") && !strings.Contains(full, cmd.name+"\n") {
			t.Fatalf("full help omitted %q", cmd.name)
		}
	}
	if !strings.Contains(show("job"), "repo job resume RELPATH   (alias: repo job retry)") || !strings.Contains(show("job", "retry", "--help"), "Alias for repo job resume") {
		t.Fatal("job retry alias is missing from help")
	}
}

func TestDaemonRunArguments(t *testing.T) {
	cmd, _ := lookup("daemon run")
	for _, args := range [][]string{nil, {"--all"}} {
		if err := checkArgs(cmd, args); err != nil {
			t.Errorf("daemon run %v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"all"}, {"--oops"}, {"--all", "repo"}} {
		if err := checkArgs(cmd, args); err == nil {
			t.Errorf("daemon run %v unexpectedly accepted", args)
		}
	}
}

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

func TestBlobPullAllPatternsAndLiteralArguments(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := t.TempDir()
	runCLI := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(t.Context(), append([]string{"-C", root}, args...), &out, io.Discard); err != nil {
			t.Fatalf("%v: %s (%v)", args, out.String(), err)
		}
		return out.String()
	}
	runCLI("repo", "create")
	runCLI("repo", "rules", "--mime", "*/*")
	paths := []string{"album/deep/picture.jpg", "cover.png", "literal[1].jpeg", "--help", "clips/film.mp4"}
	for _, name := range paths {
		dest := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runCLI("repo", "commit")
	for _, name := range paths {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(data) != name {
			t.Fatalf("download %q: %q, %v", name, data, err)
		}
	}
	runCLI("repo", "blob", "pull", "*.jpg", "cover.png", "literal[1].jpeg")
	for _, name := range paths[:3] {
		verify(name)
	}
	if _, err := os.Stat(filepath.Join(root, "clips/film.mp4")); !os.IsNotExist(err) {
		t.Fatalf("selector unexpectedly downloaded film: %v", err)
	}
	runCLI("repo", "blob", "pull", "--", "--help")
	verify("--help")
	runCLI("repo", "blob", "pull")
	for _, name := range paths {
		verify(name)
	}
}

func TestForgetMissingRegisteredRepo(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	a, b := filepath.Join(tmp, "test2"), filepath.Join(tmp, "test3")
	runOK := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(t.Context(), args, &out, io.Discard); err != nil {
			t.Fatal(args, err)
		}
		return out.String()
	}
	runOK("repo", "create", a)
	runOK("repo", "create", b)
	if err := os.Rename(a, a+"-saved"); err != nil {
		t.Fatal(err)
	}
	runOK("-C", a, "repo", "delete", "--force")
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatal("missing directory recreated", err)
	}
	if got := runOK("repo", "list"); got != b+"\n" {
		t.Fatal(got)
	}
	runOK("repo", "delete", "--force", a)
	if err := os.Rename(a+"-saved", a); err != nil {
		t.Fatal(err)
	}
	runOK("repo", "open", a)
	if err := os.Rename(a, a+"-saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	runOK("repo", "delete", a, "--force")
	if got := runOK("repo", "list"); got != b+"\n" {
		t.Fatal("forgot symlink target", got)
	}
	runOK("repo", "delete", b)
	if got := runOK("repo", "list"); got != "" {
		t.Fatal(got)
	}
}
