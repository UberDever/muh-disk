package disk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OpenSSH runs the command through the destination user's shell. Expand the
// installation directories there, including for noninteractive sessions.
const remoteCLI = `env PATH="$PATH:/usr/local/bin:$HOME/.local/bin" muh-disk`

const pointerDir = ".muh-disk/blobs/"

type Options struct {
	Device, MIME, History, GitDir string
	Stage                         bool
}
type Repo struct {
	safeDirectory       string
	Root, State, Branch string
	Options
	Peers map[string]string
}

var nameRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")
var hostRE = regexp.MustCompile("^([A-Za-z0-9_][A-Za-z0-9._-]*@)?[A-Za-z0-9][A-Za-z0-9.-]*$")
var mimeRE = regexp.MustCompile("^[a-zA-Z0-9.+_-]+/([a-zA-Z0-9.+_-]+|[*])$")

func Endpoint(s string) (host, path string, err error) {
	if filepath.IsAbs(s) {
		return "", filepath.Clean(s), nil
	}
	if strings.HasPrefix(s, "ssh://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", err
		}
		address := u.Hostname()
		if u.User != nil {
			if _, ok := u.User.Password(); ok {
				return "", "", errors.New("password in peer URL")
			}
			address = u.User.Username() + "@" + address
		}
		port := 0
		if u.Port() != "" {
			port, err = strconv.Atoi(u.Port())
			if err != nil || port == 0 {
				return "", "", errors.New("invalid SSH port")
			}
		}
		host, err := pairHost(address, port)
		if err != nil {
			return "", "", err
		}
		if host.Host != u.Host || u.RawQuery != "" || u.Fragment != "" || !filepath.IsAbs(u.Path) || strings.ContainsAny(u.Path, "\r\n\x00") {
			return "", "", errors.New("invalid SSH repository URL")
		}
		return host.String(), u.Path, nil
	}
	h, p, ok := strings.Cut(s, ":")
	if !ok || !hostRE.MatchString(h) || !filepath.IsAbs(p) || strings.ContainsAny(p, "\r\n\x00") {
		return "", "", fmt.Errorf("use an absolute path or SSH host:/absolute/path")
	}
	return h, filepath.Clean(p), nil
}
func gitCmd(dir string, env []string, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_MERGE_AUTOEDIT=no")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=6")
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		reason := strings.TrimSpace(stderr.String() + " " + string(out))
		return out, fmt.Errorf("git %s: %w: %s", args[0], err, reason)
	}
	return out, nil
}
func (r *Repo) gitWithInput(env []string, input []byte, args ...string) ([]byte, error) {
	if r.safeDirectory != "" {
		args = append([]string{"-c", "safe.directory=" + r.safeDirectory}, args...)
	}
	return gitCmd(r.Root, env, input, args...)
}
func (r *Repo) git(args ...string) ([]byte, error) { return r.gitWithInput(nil, nil, args...) }
func (r *Repo) value(args ...string) (string, error) {
	b, e := r.git(args...)
	return strings.TrimSuffix(string(b), "\n"), e
}
func (r *Repo) headRevision() (string, error) {
	revision, err := r.value("rev-parse", "--verify", "--quiet", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil // Unborn branch.
	}
	return revision, err
}
func (r *Repo) hasHead() bool {
	revision, err := r.headRevision()
	return err == nil && revision != ""
}
func (r *Repo) requireRevision(expected string) error {
	revision, err := r.headRevision()
	if err == nil && revision != expected {
		err = errors.New("Git HEAD changed while scanning; review changes and retry")
	}
	return err
}
func (r *Repo) readConfig() error {
	b, err := os.ReadFile(filepath.Join(r.State, "settings"))
	if err != nil {
		return fmt.Errorf("run muh-disk setup for this worktree: %w", err)
	}
	f, err := decode(b)
	if err != nil || len(f) < 4 || (len(f)-4)%2 != 0 {
		return errors.New("invalid muh-disk settings")
	}
	r.Options = Options{Device: f[0], History: f[1], MIME: f[2], Stage: f[3] == "true"}
	r.Peers = map[string]string{}
	for i := 4; i < len(f); i += 2 {
		r.Peers[f[i]] = f[i+1]
	}
	return nil
}
func (r *Repo) saveConfig() error {
	f := []string{r.Device, r.History, r.MIME, strconv.FormatBool(r.Stage)}
	for _, p := range r.PeerNames() {
		f = append(f, p, r.Peers[p])
	}
	return atomicFile(filepath.Join(r.State, "settings"), encode(f...))
}
func (r *Repo) PeerNames() []string {
	var keys []string
	for k := range r.Peers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func openGit(dir string, enrolling bool) (*Repo, error) {
	r := &Repo{Root: dir}
	root, err := r.value("rev-parse", "--show-toplevel")
	if err != nil && runtime.GOOS == "android" {
		path, pathErr := filepath.Abs(dir)
		if pathErr == nil {
			path, pathErr = filepath.EvalSymlinks(path)
		}
		if pathErr == nil && sharedWorktreePath(path) && (enrolling || rememberedWorktree(path)) {
			r.safeDirectory = path
			root, err = r.value("rev-parse", "--show-toplevel")
			if err == nil && root != path {
				return nil, errors.New("select the enrolled repository root")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	r.Root = root
	gd, err := r.value("rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	r.State = filepath.Join(gd, "muh-disk")
	r.Branch, err = r.value("symbolic-ref", "--short", "HEAD")
	if err != nil {
		return nil, errors.New("check out a local branch first")
	}
	return r, nil
}
func Open(dir string) (*Repo, error) {
	return openConfigured(dir, false)
}
func openConfigured(dir string, enrolling bool) (*Repo, error) {
	r, err := openGit(dir, enrolling)
	if err != nil {
		return nil, err
	}
	if err = r.readConfig(); err != nil {
		return nil, err
	}
	return r, nil
}
func Defaults() Options {
	host, _ := os.Hostname()
	if host == "" {
		host = "device"
	}
	return Options{Device: host, History: "full", MIME: "image/*,video/*,audio/*,application/octet-stream", Stage: true}
}
func Setup(path string, o Options) (*Repo, error) {
	return ConfigureRepo(path, "setup", func(settings *Options) { *settings = o })
}

// The final Git directory may not exist yet. Resolve its existing ancestors
// before git init can create repository state inside the user's files.
func resolveGitDir(path string) (string, error) {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return filepath.EvalSymlinks(path)
	}
	parent, err := resolveGitDir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func setupWorktree(path string, o Options) (*Repo, error) {
	if strings.TrimSpace(o.Device) == "" || strings.ContainsAny(o.Device, "\r\n\x00") {
		return nil, errors.New("enter a device name")
	}
	if o.History != "full" && o.History != "none" {
		n, e := strconv.Atoi(strings.TrimSuffix(o.History, "d"))
		if !strings.HasSuffix(o.History, "d") || n <= 0 || n > 36500 || e != nil {
			return nil, errors.New("history must be full, none, or a positive number of days such as 30d")
		}
	}
	for _, p := range strings.Split(o.MIME, ",") {
		if p != "" && !mimeRE.MatchString(p) {
			return nil, fmt.Errorf("invalid MIME rule %q", p)
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(abs, 0755); err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	var gitDir string
	if o.GitDir != "" {
		requested, err := filepath.Abs(o.GitDir)
		if err != nil {
			return nil, err
		}
		gitDir, err = resolveGitDir(requested)
		if err != nil {
			return nil, err
		}
	}
	if _, err = os.Lstat(filepath.Join(abs, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, e := gitCmd(abs, nil, nil, "rev-parse", "--show-toplevel"); e == nil {
			return nil, errors.New("select the repository root, not a nested directory")
		}
		args := []string{"init", "-b", "main"}
		if gitDir != "" {
			if rel, err := filepath.Rel(abs, gitDir); err != nil || filepath.IsLocal(rel) {
				return nil, errors.New("--git-dir must be outside the data directory")
			}
			args = append(args, "--separate-git-dir="+gitDir)
		}
		if _, err = gitCmd(abs, nil, nil, args...); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	r, err := openGit(abs, true)
	if err != nil {
		return nil, err
	}
	if gitDir != "" && gitDir != filepath.Dir(r.State) {
		return nil, errors.New("the existing worktree uses a different Git directory; set --git-dir when creating the worktree")
	}
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err = os.Stat(filepath.Join(r.State, "settings")); err == nil {
		if err = r.readConfig(); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if _, e := os.Lstat(filepath.Join(r.Root, ".muh-disk")); e == nil {
		// An existing clone can already contain committed pointers.
		known, e := r.git("ls-files", "-z", "--", ".muh-disk")
		if e != nil || len(known) == 0 {
			return nil, errors.New(".muh-disk is reserved; move the existing entry before enrolling")
		}
		for _, p := range split0(known) {
			if !strings.HasPrefix(p, pointerDir) && !strings.HasPrefix(p, deletedDir) {
				return nil, fmt.Errorf("unexpected file in reserved directory: %q", p)
			}
		}
	}
	r.Options = o
	if _, e := r.git("config", "--get", "user.name"); e != nil {
		if _, err = r.git("config", "--local", "user.name", o.Device); err != nil {
			return nil, err
		}
	}
	if _, e := r.git("config", "--get", "user.email"); e != nil {
		if _, err = r.git("config", "--local", "user.email", "muh-disk@localhost"); err != nil {
			return nil, err
		}
	}
	if err = r.saveConfig(); err != nil {
		return nil, err
	}
	return r, nil
}
func (r *Repo) Peer(name, target string) error {
	return r.ChangePeer("set", name, target)
}

func (r *Repo) ChangePeer(action, name, target string) error {
	if !nameRE.MatchString(name) {
		return errors.New("use letters, digits, dot, underscore or dash for a peer name")
	}
	if action != "delete" {
		host, path, err := Endpoint(target)
		if err != nil {
			return err
		}
		if host == "" {
			if p, e := filepath.EvalSymlinks(path); e == nil && p == r.Root {
				return errors.New("a repository cannot peer with itself")
			}
		}
	}
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return err
	}
	defer done()
	if err = r.readConfig(); err != nil {
		return err
	}
	_, exists := r.Peers[name]
	switch action {
	case "create":
		if exists {
			return fmt.Errorf("peer %q already exists", name)
		}
	case "update", "delete":
		if !exists {
			return fmt.Errorf("unknown peer %q", name)
		}
	case "pair":
		if exists {
			if r.Peers[name] == target {
				return nil
			}
			return fmt.Errorf("peer %q has another destination; choose --name NAME", name)
		}
	case "set": // Legacy peer NAME TARGET.
	default:
		return fmt.Errorf("unknown peer action %q", action)
	}
	if action == "delete" {
		delete(r.Peers, name)
	} else {
		r.Peers[name] = target
	}
	return r.saveConfig()
}
