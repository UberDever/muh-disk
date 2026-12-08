//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
)

type bootOptions struct{ user, config string }

func parseBootOptions(args []string) (bootOptions, error) {
	var o bootOptions
	for i := 0; i < len(args); i += 2 {
		if i+1 == len(args) || args[i+1] == "" {
			return o, fmt.Errorf("%s needs a value", args[i])
		}
		switch args[i] {
		case "--user":
			o.user = args[i+1]
		case "--config-home":
			o.config = args[i+1]
			if !filepath.IsAbs(o.config) {
				return o, errors.New("--config-home needs an absolute directory")
			}
		default:
			return o, fmt.Errorf("unknown option %q", args[i])
		}
	}
	return o, nil
}

func serviceUser(name string) (*user.User, error) {
	if name != "" {
		return user.Lookup(name)
	}
	uid := strconv.Itoa(os.Getuid())
	if uid == "0" {
		uid = os.Getenv("SUDO_UID")
		if uid == "" || uid == "0" {
			return nil, errors.New("choose the ordinary account that owns the repos with --user NAME")
		}
	}
	return user.LookupId(uid)
}

func bootCommand(ctx context.Context, action string, options bootOptions, out, diag io.Writer) error {
	if options.config != "" && action != "install" {
		return errors.New("--config-home applies to daemon install")
	}
	account, err := serviceUser(options.user)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 || !filepath.IsAbs(account.HomeDir) {
		return errors.New("the service needs an ordinary account with a home directory")
	}
	if os.Geteuid() != 0 && uint32(os.Getuid()) != uint32(uid) {
		return errors.New("run as the account that owns the repos, or as administrator with --user NAME")
	}
	config := options.config
	if config == "" && os.Geteuid() != 0 && action == "install" {
		config, err = os.UserConfigDir()
		if err != nil {
			return err
		}
	}
	if config == "" {
		config = filepath.Join(account.HomeDir, ".config")
	}
	if !filepath.IsAbs(config) {
		return errors.New("XDG_CONFIG_HOME must be absolute")
	}
	if os.Geteuid() != 0 && action != "status" {
		args := []string{"daemon", action, "--user", account.Username}
		if action == "install" {
			args = append(args, "--config-home", config)
		}
		sudo := "/usr/bin/sudo"
		if _, err := os.Stat(sudo); err != nil {
			hint := "muh-disk daemon " + action + " --user " + shellArg(account.Username)
			if action == "install" {
				hint += " --config-home " + shellArg(config)
			}
			return fmt.Errorf("administrator access required. As root, run %s", hint)
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, sudo, append([]string{"--", self}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, diag
		return cmd.Run()
	}

	s := bootService{root: "/", name: fmt.Sprintf("muh-disk-%d", uid), uid: strconv.FormatUint(uid, 10), home: account.HomeDir, config: config, username: account.Username, image: "/proc/self/exe"}
	return s.manage(ctx, action, out, diag)
}

type bootService struct {
	root, name, uid, username, home, config, image string
	owner                                          uint32 // root on the system, current user in isolated tests
}

func shellArg(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (s bootService) system(path string) string { return filepath.Join(s.root, path) }

// All privileged script and image replacements take place below administrator-
// controlled directories. Refuse symlinks, writable parents and alien files.
func (s bootService) protected(path string, directory bool) error {
	if !strings.HasPrefix(path, strings.TrimSuffix(s.root, "/")+"/") && path != s.root {
		return fmt.Errorf("path is outside the service root: %s", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() != directory || (!directory && !info.Mode().IsRegular()) || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != s.owner {
		return fmt.Errorf("unsafe owner, mode or type for %s", path)
	}
	if path == s.root {
		return nil
	}
	return s.protected(filepath.Dir(path), true)
}

func (s bootService) installed(script string) (bool, error) {
	if err := s.protected(filepath.Dir(script), true); err != nil {
		return false, err
	}
	if err := s.protected(script, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	data, err := os.ReadFile(script)
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(string(data), s.marker()) {
		return false, fmt.Errorf("existing %s belongs to another service", script)
	}
	return true, nil
}

func (s bootService) marker() string {
	return "#!/bin/sh\n# Managed by muh-disk daemon install for " + s.name + "\n"
}

func (s bootService) script(binary, helper string) string {
	return s.marker() + fmt.Sprintf(`### BEGIN INIT INFO
# Provides:          %s
# Required-Start:    $remote_fs $network
# Required-Stop:     $remote_fs $network
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: Serve registered muh-disk repositories
### END INIT INFO
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
HOME=%s
XDG_CONFIG_HOME=%s
USER=%s
LOGNAME=$USER
export PATH HOME XDG_CONFIG_HOME USER LOGNAME
bin=%s
helper=%s
uid=%s
pidfile=%s
status() { "$helper" --status --user "$uid" --pidfile "$pidfile" --exec "$bin"; }
case "${1:-}" in
  start)
    "$helper" --start --quiet --oknodo --background --make-pidfile --pidfile "$pidfile" --user "$uid" --chuid "$uid" --chdir / --exec "$bin" -- daemon run --all
    sleep 1
    status || { echo "Service failed to start. Stop any manually running daemon run --all and retry." >&2; exit 1; }
    ;;
  stop)
    "$helper" --stop --quiet --oknodo --retry TERM/30/KILL/5 --user "$uid" --pidfile "$pidfile" --exec "$bin"
    rm -f "$pidfile"
    ;;
  restart|force-reload) "$0" stop && "$0" start ;;
  status) status ;;
  *) echo "Usage: $0 {start|stop|restart|status}" >&2; exit 2 ;;
esac
`, s.name, shellArg(s.home), shellArg(s.config), shellArg(s.username), shellArg(binary), shellArg(helper), s.uid, shellArg(s.system("/run/"+s.name+".pid")))
}

func stageExecutable(dst string, src io.Reader) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(dst), ".muh-disk-*")
	if err != nil {
		return "", err
	}
	if _, err = io.Copy(f, src); err == nil {
		err = f.Chmod(0755)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (s bootService) helper(name string) (string, error) {
	for _, dir := range []string{"/usr/sbin", "/sbin"} {
		path := s.system(filepath.Join(dir, name))
		path, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := s.protected(path, false); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("SysVinit helper %s is required", name)
}

func (s bootService) manage(ctx context.Context, action string, out, diag io.Writer) error {
	script := s.system("/etc/init.d/" + s.name)
	binary := s.system("/usr/lib/muh-disk/" + s.name)
	run := func(path string, args ...string) error {
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
		cmd.Stdout, cmd.Stderr = out, diag
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s: %w", filepath.Base(path), strings.Join(args, " "), err)
		}
		return nil
	}

	// Serialize upgrades and removals, including the stop of the old executable
	// before atomic replacement (start-stop-daemon matches its inode).
	initDir := filepath.Dir(script)
	if err := s.protected(initDir, true); err != nil {
		return err
	}
	lock, err := os.Open(initDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	installed, err := s.installed(script)
	if err != nil {
		return err
	}
	if !installed && action != "install" {
		fmt.Fprintln(out, "Boot service is not installed for", s.username)
		return nil
	}
	if action == "status" {
		if err := run(script, "status"); err != nil {
			return fmt.Errorf("boot service for %s is installed but is not running or its status is unavailable: %w", s.username, err)
		}
		fmt.Fprintln(out, "Boot service is installed and running for", s.username)
		return nil
	}
	update, err := s.helper("update-rc.d")
	if err != nil {
		return err
	}
	if err = s.protected(s.system("/usr/lib"), true); err != nil {
		return err
	}
	dir := filepath.Dir(binary)
	if action == "install" {
		if err = os.Mkdir(dir, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if err := s.protected(dir, true); err != nil && !(errors.Is(err, os.ErrNotExist) && action == "uninstall") {
		return err
	}
	hasImage := true
	if err := s.protected(binary, false); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		hasImage = false
	}
	if !installed && hasImage {
		return fmt.Errorf("existing %s has no matching boot service", binary)
	}
	if action == "uninstall" {
		if hasImage {
			if err = run(script, "stop"); err != nil {
				return err
			}
		}
		if err = run(update, "-f", s.name, "remove"); err != nil {
			return err
		}
		if hasImage {
			if err = os.Remove(binary); err != nil {
				return err
			}
		}
		if err = os.Remove(script); err != nil {
			return err
		}
		fmt.Fprintln(out, "Removed boot service for", s.username)
		return nil
	}

	helper, err := s.helper("start-stop-daemon")
	if err != nil {
		return err
	}
	image, err := os.Open(s.image)
	if err != nil {
		return err
	}
	defer image.Close()
	nextImage, err := stageExecutable(binary, image)
	if err != nil {
		return err
	}
	defer os.Remove(nextImage)
	nextScript, err := stageExecutable(script, strings.NewReader(s.script(binary, helper)))
	if err != nil {
		return err
	}
	defer os.Remove(nextScript)
	if installed && hasImage {
		if err = run(script, "stop"); err != nil {
			return err
		}
	}
	if err = os.Rename(nextScript, script); err != nil {
		return err
	}
	if err = os.Rename(nextImage, binary); err != nil {
		return err
	}
	if err = errors.Join(atomicfile.SyncDir(initDir), atomicfile.SyncDir(dir)); err != nil {
		return err
	}
	if err = run(update, s.name, "defaults"); err != nil {
		return err
	}
	if err = run(update, s.name, "enable"); err != nil {
		return err
	}
	if err = run(script, "start"); err != nil {
		return fmt.Errorf("registered for boot but startup failed: %w", err)
	}
	fmt.Fprintln(out, "Boot service installed and running for", s.username)
	return nil
}
