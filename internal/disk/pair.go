package disk

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/internal/pairui"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Use the same authority for Git's SSH URL and direct OpenSSH sessions.
func pairHost(address string, port int) (*url.URL, error) {
	if port < 0 || port > 65535 {
		return nil, errors.New("SSH port must be 1 through 65535")
	}
	u := &url.URL{Scheme: "ssh"}
	user, hostname, ok := strings.Cut(address, "@")
	if ok {
		if !hostRE.MatchString(user+"@x") || strings.Contains(user, "@") {
			return nil, errors.New("invalid SSH user")
		}
		u.User = url.User(user)
	} else {
		hostname = address
	}
	if ip, err := netip.ParseAddr(hostname); err == nil && ip.Is6() && ip.Zone() == "" {
		u.Host = "[" + hostname + "]"
	} else if !hostRE.MatchString(hostname) || strings.Contains(hostname, "@") {
		return nil, errors.New("use an IP address or [user@]hostname; use --port for a custom port")
	} else {
		u.Host = hostname
	}
	if port != 0 {
		u.Host = net.JoinHostPort(hostname, strconv.Itoa(port))
	}
	return u, nil
}

func checkPairDialog() error {
	if ticket := os.Getenv("MUH_DISK_PAIR_TICKET"); ticket != "" {
		if _, err := pairui.Ask(ticket, pairui.Request{Kind: "active"}); err != nil {
			return errors.New("pairing dialog closed")
		}
	}
	return nil
}

func pairingKey(w io.Writer) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".ssh")
	for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
		key := filepath.Join(dir, name)
		if _, err := os.Stat(key); err == nil {
			if _, err = os.Stat(key + ".pub"); err != nil {
				return "", fmt.Errorf("read public key for %s: %w", key, err)
			}
			return key + ".pub", nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".muh-disk-key-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	fresh := filepath.Join(tmp, "key")
	cmd := exec.Command("ssh-keygen", "-t", "ed25519", "-f", fresh)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, w, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("create SSH key: %w", err)
	}
	key := filepath.Join(dir, "id_ed25519")
	// Link without replacing an existing identity, even if pair runs twice.
	if _, err := os.Lstat(key + ".pub"); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("public key path already exists or is inaccessible: %s.pub", key)
	}
	if err := checkPairDialog(); err != nil {
		return "", err
	}
	if err := os.Link(fresh, key); err != nil {
		return "", err
	}
	if err := os.Link(fresh+".pub", key+".pub"); err != nil {
		return "", fmt.Errorf("public key installation: %w", err)
	}
	return key + ".pub", nil
}

func remoteWorktree(raw []byte, in io.Reader, w io.Writer) (string, error) {
	var paths []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" && len(raw) == 0 {
			break
		}
		encoded, ok := strings.CutPrefix(line, "repo\t")
		b, err := base64.RawURLEncoding.DecodeString(encoded)
		path := string(b)
		if !ok || err != nil || !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n\x00") {
			return "", errors.New("invalid remote repo list")
		}
		paths = append(paths, path)
	}
	return chooseWorktree("remote", paths, in, w)
}

func chooseWorktree(side string, paths []string, in io.Reader, w io.Writer) (string, error) {
	switch len(paths) {
	case 0:
		return "", fmt.Errorf("enroll a %s folder with muh-disk repo create DIRECTORY, then pair again", side)
	case 1:
		return paths[0], nil
	}
	if ticket := os.Getenv("MUH_DISK_PAIR_TICKET"); ticket != "" {
		value, err := pairui.Ask(ticket, pairui.Request{Kind: "choice", Text: "Choose the " + side + " repository", Choices: paths})
		if err != nil {
			return "", err
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > len(paths) {
			return "", errors.New("invalid selection")
		}
		return paths[n-1], nil
	}
	for i, path := range paths {
		fmt.Fprintf(w, "%d. %q\n", i+1, path)
	}
	fmt.Fprintf(w, "Choose a %s repository by number: ", side)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(paths) {
		return "", errors.New("invalid repository selection")
	}
	return paths[n-1], nil
}

func Pair(dir string, explicit bool, address string, port int, name string, w io.Writer) error {
	u, err := pairHost(address, port)
	if err != nil {
		return err
	}
	if name == "" {
		name = strings.ReplaceAll(u.Hostname(), ":", "-")
		if !nameRE.MatchString(name) {
			name = "peer-" + name
		}
	}
	if !nameRE.MatchString(name) {
		return errors.New("invalid peer name")
	}
	r, err := Open(dir)
	if err != nil && !explicit {
		paths, listErr := Repos()
		if listErr != nil {
			return listErr
		}
		path, selectErr := chooseWorktree("local", paths, os.Stdin, w)
		if selectErr != nil {
			return selectErr
		}
		r, err = Open(path)
	}
	if err != nil {
		return err
	}
	destination := u.Hostname()
	if u.User != nil {
		destination = u.User.Username() + "@" + destination
	}
	opts := []string{"-o", "ConnectTimeout=8"}
	if port != 0 {
		opts = append(opts, "-p", strconv.Itoa(port))
	}
	ssh := func(args ...string) *exec.Cmd {
		cmd := exec.Command("ssh", append(append([]string{}, opts...), args...)...)
		cmd.Stderr = os.Stderr
		return cmd
	}
	batch := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "--", destination}
	hasAccess := func() bool {
		probe := ssh(append(batch, "true")...)
		probe.Stderr = io.Discard
		return probe.Run() == nil
	}
	const agentHint = "SSH needs an unlocked key for unattended sync. In this shell run ssh-add (or ssh-add PATH_TO_PRIVATE_KEY). If there is no agent, run eval \"$(ssh-agent -s)\" first. Then retry pairing."
	login := func(options ...string) error {
		cmd := ssh(append(options, "--", destination, "true")...)
		cmd.Stdin, cmd.Stdout = os.Stdin, w
		return cmd.Run()
	}
	if !hasAccess() {
		// If the key already works, let OpenSSH cache it in the current agent.
		// Successful interactive authentication alone is insufficient for workers.
		if err := login("-o", "StrictHostKeyChecking=ask", "-o", "PreferredAuthentications=publickey", "-o", "AddKeysToAgent=yes"); err == nil {
			if !hasAccess() {
				return errors.New(agentHint)
			}
		} else {
			if err := login("-o", "StrictHostKeyChecking=yes", "-o", "AddKeysToAgent=yes"); err != nil {
				return fmt.Errorf("SSH login failed; check the address, account and port: %w", err)
			}
			if !hasAccess() {
				pub, err := pairingKey(w)
				if err != nil {
					return err
				}
				args := append([]string{"-i", pub, "-o", "StrictHostKeyChecking=yes", "-o", "AddKeysToAgent=yes"}, opts...)
				cmd := exec.Command("ssh-copy-id", append(args, destination)...)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, w, os.Stderr
				if err := cmd.Run(); err != nil {
					return fmt.Errorf("install public key: %w", err)
				}
				if !hasAccess() {
					if err := login("-o", "StrictHostKeyChecking=yes", "-o", "PreferredAuthentications=publickey", "-o", "AddKeysToAgent=yes", "-i", strings.TrimSuffix(pub, ".pub")); err != nil {
						return fmt.Errorf("SSH could not use the installed key: %w", err)
					}
					if !hasAccess() {
						return errors.New(agentHint)
					}
				}
			}
		}
	}
	raw, err := ssh(append(batch, remoteCLI, "repo", "list", "--porcelain")...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 127 {
			return fmt.Errorf("on %s install the muh-disk CLI in ~/.local/bin or on the SSH PATH, then retry pairing", destination)
		}
		return fmt.Errorf("list remote repositories on %s: %w", destination, err)
	}
	path, err := remoteWorktree(raw, os.Stdin, w)
	if err != nil {
		return err
	}
	u.Path = path
	if err := checkPairDialog(); err != nil {
		return err
	}
	if err := r.ChangePeer("pair", name, u.String()); err != nil {
		return err
	}
	fmt.Fprintf(w, "Paired %s with %q. Run muh-disk repo sync to exchange metadata.\n", name, path)
	return nil
}
