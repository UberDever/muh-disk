//go:build linux

package main

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Exercise the real CLI entry point when the isolated init script starts the
// test executable as a child. Ordinary go test invocations use the test runner.
func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), "muh-disk-") && slices.Equal(os.Args[1:], []string{"daemon", "run", "--all"}) {
		main()
		return
	}
	os.Exit(m.Run())
}

func bootFixture(t *testing.T) bootService {
	t.Helper()
	root := t.TempDir()
	s := bootService{root: root, owner: uint32(os.Getuid()), name: "muh-disk-1003", uid: "1003", username: "testuser", home: "/home/test ' user", config: "/mnt/user's config/$(touch SENTINEL)", image: filepath.Join(root, "image")}
	for _, dir := range []string{"etc/init.d", "usr/sbin", "usr/lib", "run"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	log := shellArg(filepath.Join(root, "calls"))
	running := shellArg(filepath.Join(root, "running"))
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write(s.system("/usr/sbin/update-rc.d"), "#!/bin/sh\necho \"$@\" >>"+log+"\n")
	write(s.system("/usr/sbin/start-stop-daemon"), `#!/bin/sh
printf '%s\n' "$HOME" "$XDG_CONFIG_HOME" "$USER" "$@" >>`+log+`
case "$1" in
--start) touch `+running+`;;
--status) test -f `+running+`;;
--stop) rm -f `+running+`;;
esac
`)
	write(s.image, "first executable")
	return s
}

func TestSysVBootInstallUpgradeAndUninstall(t *testing.T) {
	s := bootFixture(t)
	runService := func(action string) string {
		t.Helper()
		var out bytes.Buffer
		if err := s.manage(t.Context(), action, &out, &out); err != nil {
			t.Fatalf("%s: %v\n%s", action, err, out.String())
		}
		return out.String()
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if v := runService("status"); !strings.Contains(v, "not installed") {
		t.Fatal(v)
	}
	runService("install")
	if v := runService("status"); !strings.Contains(v, "installed and running") {
		t.Fatal(v)
	}
	image := s.system("/usr/lib/muh-disk/" + s.name)
	script := s.system("/etc/init.d/" + s.name)
	log := s.system("/calls")
	for _, p := range []string{image, script} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0755 {
			t.Fatalf("installed %s: %v %v", p, st, err)
		}
	}
	if read(image) != "first executable" {
		t.Fatal("wrong installed binary")
	}
	calls := read(log)
	for _, want := range []string{s.name + " defaults", s.name + " enable", s.home + "\n" + s.config + "\ntestuser", "--chuid\n1003", "--exec\n" + image + "\n--\ndaemon\nrun\n--all"} {
		if !strings.Contains(calls, want) {
			t.Fatalf("missing service settings %q:\n%s", want, calls)
		}
	}
	if err := os.WriteFile(s.image, []byte("second executable"), 0755); err != nil {
		t.Fatal(err)
	}
	runService("install")
	if read(image) != "second executable" {
		t.Fatal("service image was not upgraded")
	}
	if calls := read(log); !strings.Contains(calls, "--stop\n") || strings.Count(calls, "--start\n") != 2 {
		t.Fatalf("upgrade did not restart service:\n%s", calls)
	}
	runService("uninstall")
	runService("uninstall")
	for _, path := range []string{script, image} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s remains: %v", path, err)
		}
	}
	if calls := read(log); !strings.Contains(calls, "-f "+s.name+" remove") {
		t.Fatalf("boot links not removed:\n%s", calls)
	}
}

func TestSysVRefusesForeignOrWritableStartupFiles(t *testing.T) {
	for _, unsafe := range []string{"foreign script", "writable script", "symlink", "untrusted binary directory"} {
		t.Run(unsafe, func(t *testing.T) {
			s := bootFixture(t)
			script := s.system("/etc/init.d/" + s.name)
			sentinel := s.system("/unexpected")
			marker := s.marker()
			switch unsafe {
			case "foreign script":
				marker = "#!/bin/sh\n"
			case "untrusted binary directory":
				dir := s.system("/usr/lib/muh-disk")
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0777); err != nil {
					t.Fatal(err)
				}
			}
			payload := marker + "touch " + shellArg(sentinel) + "\n"
			if unsafe == "symlink" {
				if err := os.Symlink(s.image, script); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(script, []byte(payload), 0755); err != nil {
				t.Fatal(err)
			}
			if unsafe == "writable script" {
				if err := os.Chmod(script, 0777); err != nil {
					t.Fatal(err)
				}
			}
			err := s.manage(t.Context(), "install", io.Discard, io.Discard)
			if err == nil {
				t.Fatal("unsafe install succeeded")
			}
			if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
				t.Fatal("executed an unsafe init script")
			}
		})
	}
}

func TestBootOptionsAndScheduleHelp(t *testing.T) {
	o, err := parseBootOptions([]string{"--user", "linux", "--config-home", "/media/config"})
	if err != nil || o != (bootOptions{user: "linux", config: "/media/config"}) {
		t.Fatal(o, err)
	}
	for _, args := range [][]string{{"--user"}, {"--config-home", "relative"}, {"--oops", "value"}} {
		if _, err := parseBootOptions(args); err == nil {
			t.Fatalf("invalid options accepted: %v", args)
		}
	}
	for _, tc := range [][2]string{{"daemon status", "--boot"}, {"daemon install", "SysVinit"}, {"schedule set", "HH:MM"}, {"schedule off", "Turn off"}} {
		var out bytes.Buffer
		args := strings.Fields(tc[0] + " --help")
		err := run(t.Context(), args, &out, io.Discard)
		if err != nil || !strings.Contains(out.String(), tc[1]) {
			t.Fatalf("%v: %s (%v)", args, out.String(), err)
		}
	}
}

func TestSysVStartsRealSupervisorAsRepoOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary user for the isolated service")
	}
	var helper []byte
	for _, path := range []string{"/usr/sbin/start-stop-daemon", "/sbin/start-stop-daemon"} {
		if data, err := os.ReadFile(path); err == nil {
			helper = data
			break
		}
	}
	if helper == nil {
		t.Skip("start-stop-daemon is unavailable")
	}
	s := bootFixture(t)
	s.uid = strconv.Itoa(os.Getuid())
	s.home, s.config, s.image = filepath.Join(s.root, "home"), filepath.Join(s.root, "config"), "/proc/self/exe"
	t.Setenv("XDG_CONFIG_HOME", s.config)
	if err := os.WriteFile(s.system("/usr/sbin/start-stop-daemon"), helper, 0755); err != nil {
		t.Fatal(err)
	}
	addr, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(addr.Addr().(*net.TCPAddr).Port)
	addr.Close()
	repo := filepath.Join(s.root, "files")
	if err := run(t.Context(), []string{"repo", "create", repo, "--port", port}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	set := []string{"-C", repo, "schedule", "set", time.Now().Format("15:04")}
	if err := run(t.Context(), set, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := s.manage(t.Context(), "install", &log, &log); err != nil {
		t.Fatalf("isolated install: %s (%v)", log.String(), err)
	}
	defer func() {
		if err := s.manage(t.Context(), "uninstall", &log, &log); err != nil {
			t.Errorf("isolated uninstall: %s (%v)", log.String(), err)
		}
	}()
	status := []string{"-C", repo, "daemon", "status"}
	show := []string{"-C", repo, "schedule", "show"}
	for deadline := time.Now().Add(10 * time.Second); ; {
		var out bytes.Buffer
		err := run(t.Context(), status, &out, io.Discard)
		if err == nil && strings.Contains(out.String(), "Daemon running (PID ") {
			out.Reset()
			err = run(t.Context(), show, &out, io.Discard)
			if err == nil && strings.Contains(out.String(), "Waiting") {
				break
			}
			// A minute boundary during the initial CLI call can make the
			// chosen civil time tomorrow. Set the current minute in that case.
			if minute := time.Now().Format("15:04"); minute != set[4] {
				set[4] = minute
				if err := run(t.Context(), set, io.Discard, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("service did not serve its owner's config: %s, %v", out.String(), err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var result bytes.Buffer
	if err := run(t.Context(), []string{"-C", repo, "schedule", "off"}, &result, io.Discard); err != nil || !strings.Contains(result.String(), "off") {
		t.Fatalf("switch schedule off through IPC: %s (%v)", result.String(), err)
	}
}
