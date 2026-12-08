//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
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

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func repoCLI(ctx context.Context, root string, args ...string) (string, error) {
	var out bytes.Buffer
	err := run(ctx, append([]string{"-C", root}, args...), &out, io.Discard)
	return out.String(), err
}

func availableTestPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func mustRepoCLI(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := repoCLI(t.Context(), root, args...)
	if err != nil {
		t.Fatalf("%v: %s (%v)", args, out, err)
	}
	return out
}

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
	for _, args := range [][]string{{"all"}, {"--oops"}, {"--all", "repo"}} {
		if err := run(t.Context(), append([]string{"daemon", "run"}, args...), io.Discard, io.Discard); err == nil {
			t.Errorf("daemon run %v unexpectedly accepted", args)
		}
	}
}

func TestRemovePeerFromList(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "repo")
	cmd := func(args ...string) string {
		t.Helper()
		out, err := repoCLI(t.Context(), root, args...)
		check(t, err)
		return strings.TrimSpace(out)
	}
	cmd("repo", "create", "--port", availableTestPort(t))
	id := strings.Repeat("a", 64)
	cmd("repo", "peer", "pair", "Phone #2\t192.168.0.124:4771#"+id)
	cmd("repo", "peer", "pair", "192.168.0.125:4771#"+id)
	if name := cmd("repo", "peer", "list"); name != "Phone #2" {
		t.Fatal(name)
	}
	listed := cmd("repo", "peer", "list", "--details")
	if listed != "Phone #2\t192.168.0.125:4771#"+id {
		t.Fatal(listed)
	}
	other := strings.Repeat("b", 64)
	cmd("repo", "peer", "pair", "[::1]:4771#"+other)
	if _, err := repoCLI(t.Context(), root, "repo", "peer", "remove", "invalid#"+id); err == nil {
		t.Fatal("malformed invitation accepted")
	}
	cmd("repo", "peer", "remove", listed)
	if got := cmd("repo", "peer", "list"); got != "Unknown peer · "+other[:8] {
		t.Fatal(got)
	}
	cmd("repo", "peer", "remove", other)
	if got := cmd("repo", "peer", "list"); got != "No peers paired" {
		t.Fatal(got)
	}
}

func TestLocalDaemonOwnsWorktree(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := filepath.Join(t.TempDir(), "repo")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := repoCLI(ctx, root, "repo", "create", "--port", availableTestPort(t)); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := repoCLI(ctx, root, "daemon", "run"); result <- err }()
	for {
		if _, err := repoCLI(ctx, root, "daemon", "status"); err == nil {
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
	check(t, os.Symlink(root, alias))
	var reply bytes.Buffer
	check(t, run(ctx, []string{"-C", alias, "daemon", "status"}, &reply, io.Discard))
	if !strings.Contains(reply.String(), fmt.Sprint(os.Getpid())) {
		t.Fatalf("daemon reply %q", reply.String())
	}
	if _, err := repoCLI(ctx, root, "repo", "update", "laptop"); err != nil {
		t.Fatal(err)
	}
	if got, err := repoCLI(ctx, root, "repo", "list"); got != root+"\n" || err != nil {
		t.Fatalf("list = %q, %v", got, err)
	}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := repoCLI(ctx, root, "repo", "open"); err == nil || !strings.Contains(err.Error(), "daemon stop") || out != "" {
		t.Fatalf("standalone daemon acknowledged a replaced worktree: %q, %v", out, err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, root); err != nil {
		t.Fatal(err)
	}
	if _, err := repoCLI(ctx, root, "repo", "delete"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		check(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := repoCLI(ctx, root, "repo", "list"); got != "" || err != nil {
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
	must := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(mustRepoCLI(t, root, args...))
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
	if _, err := repoCLI(t.Context(), root, "mime", "defaults", "extra"); err == nil {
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
	if _, err := repoCLI(t.Context(), root, "mime", "update", "audio/*"); err == nil {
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
	mustRepoCLI(t, root, "repo", "create")
	mustRepoCLI(t, root, "repo", "rules", "--mime", "*/*")
	paths := []string{"album/deep/picture.jpg", "cover.png", "literal[1].jpeg", "--help", "clips/film.mp4"}
	for _, name := range paths {
		dest := filepath.Join(root, name)
		check(t, os.MkdirAll(filepath.Dir(dest), 0700))
		check(t, os.WriteFile(dest, []byte(name), 0600))
	}
	mustRepoCLI(t, root, "repo", "commit")
	for _, name := range paths {
		check(t, os.Remove(filepath.Join(root, name)))
	}
	verify := func(name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(data) != name {
			t.Fatalf("download %q: %q, %v", name, data, err)
		}
	}
	mustRepoCLI(t, root, "repo", "blob", "pull", "*.jpg", "cover.png", "literal[1].jpeg")
	for _, name := range paths[:3] {
		verify(name)
	}
	if _, err := os.Stat(filepath.Join(root, "clips/film.mp4")); !os.IsNotExist(err) {
		t.Fatalf("selector unexpectedly downloaded film: %v", err)
	}
	mustRepoCLI(t, root, "repo", "blob", "pull", "--", "--help")
	verify("--help")
	mustRepoCLI(t, root, "repo", "blob", "pull")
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
	check(t, os.Rename(a, a+"-saved"))
	runOK("-C", a, "repo", "delete", "--force")
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatal("missing directory recreated", err)
	}
	if got := runOK("repo", "list"); got != b+"\n" {
		t.Fatal(got)
	}
	runOK("repo", "delete", "--force", a)
	check(t, os.Rename(a+"-saved", a))
	runOK("repo", "open", a)
	check(t, os.Rename(a, a+"-saved"))
	check(t, os.Symlink(b, a))
	runOK("repo", "delete", a, "--force")
	if got := runOK("repo", "list"); got != b+"\n" {
		t.Fatal("forgot symlink target", got)
	}
	runOK("repo", "delete", b)
	if got := runOK("repo", "list"); got != "" {
		t.Fatal(got)
	}
}

func TestRepoSettingsAndStatusDecisions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	a, b := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	for _, root := range []string{a, b} {
		mustRepoCLI(t, root, "repo", "create")
	}
	before := mustRepoCLI(t, b, "repo", "update")
	saved := mustRepoCLI(t, a, "repo", "update", "--original-ttl", "7d", "--mime", "image/jpeg", "--device", "tablet", "--min-bytes", "12345", "--schedule", "21:30")
	for _, v := range []string{"7d", "image/jpeg", "tablet", "12345", "21:30"} {
		if !strings.Contains(saved, v) {
			t.Fatal(saved)
		}
	}
	if _, err := repoCLI(t.Context(), a, "repo", "update", "--device", "invalid", "--schedule", "25:30"); err == nil {
		t.Fatal("invalid schedule accepted")
	}
	if mustRepoCLI(t, a, "repo", "update") != saved || mustRepoCLI(t, b, "repo", "update") != before {
		t.Fatal("settings changed outside the successful repo update")
	}
	mustRepoCLI(t, a, "repo", "update", "mime", "set-defaults")
	if !strings.Contains(mustRepoCLI(t, a, "mime", "list"), "video/*") || !strings.Contains(mustRepoCLI(t, a, "repo", "update", "schedule", "show"), "21:30") {
		t.Fatal("reset crossed setting boundaries")
	}
	mustRepoCLI(t, a, "repo", "update", "--schedule", "off")
	path := filepath.Join(a, "trip notes.txt")
	write := func() {
		t.Helper()
		check(t, os.WriteFile(path, []byte("hello"), 0600))
	}
	write()
	mustRepoCLI(t, a, "repo", "commit")
	check(t, os.Remove(path))
	check := func(row, flag string) {
		t.Helper()
		status := mustRepoCLI(t, a, "repo", "status")
		if !strings.Contains(status, row+"\ttrip notes.txt") || !strings.Contains(status, flag) || !strings.Contains(status, "Original TTL: 7d") {
			t.Fatal(status)
		}
		if strings.Contains(mustRepoCLI(t, a, "repo", "status", "--summary"), "Local changes:") {
			t.Fatal("summary contains preview")
		}
	}
	check("missing", "--delete")
	mustRepoCLI(t, a, "repo", "commit", "--delete", "trip notes.txt")
	write()
	check("restored", "--restore")
	mustRepoCLI(t, a, "repo", "commit", "--restore", "trip notes.txt")
	if status := mustRepoCLI(t, a, "repo", "status"); !strings.Contains(status, "No local file changes") {
		t.Fatal(status)
	}
}

func TestLocalRequestCancellationReachesOnlyItsCommand(t *testing.T) {
	addr := registeredAddress(t.TempDir())
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	daemon, stop := context.WithTimeout(t.Context(), 5*time.Second)
	started := make(chan struct{})
	ended := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveLocal(daemon, listener, func(ctx context.Context, args []string) result {
			if args[0] == "wait" {
				close(started)
				<-ctx.Done()
				close(ended)
			} else {
				select {
				case <-ctx.Done():
					return result{Error: ctx.Err().Error()}
				case <-time.After(25 * time.Millisecond):
				}
			}
			return result{Output: "ok"}
		})
	}()
	defer func() { stop(); <-done }()
	client, cancel := context.WithCancel(daemon)
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, _, err := localRequest(client, addr, []string{"wait"})
		returned <- err
	}()
	select {
	case <-started:
	case <-daemon.Done():
		t.Fatal("command did not start")
	}
	cancel()
	if err := <-returned; !errors.Is(err, context.Canceled) {
		t.Fatalf("client cancellation: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("daemon kept running the disconnected client's command")
	}
	// End the JSON value at the decoder's initial 512-byte buffer boundary.
	// Its trailing newline is data from a client still waiting for a response.
	padding := strings.Repeat("x", 512-len(`["check",""]`))
	reply, served, err := localRequest(daemon, addr, []string{"check", padding})
	if !served || err != nil || reply.Output != "ok" {
		t.Fatalf("independent request failed: %v, %v", reply, err)
	}
}
