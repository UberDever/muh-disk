//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/engine"
	"github.com/UberDever/muh-disk/native/version"
	"golang.org/x/sys/unix"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func repoResource(name string) bool {
	return name == "peer" || name == "blob" || name == "job" || name == "stage"
}

// Accept older scripts while presenting a single command tree in help.
func canonicalArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	if args[0] == "mime" || args[0] == "schedule" {
		args = append([]string{"repo", "update"}, args...)
	}
	if repoResource(args[0]) {
		return append([]string{"repo"}, args...)
	}
	if len(args) >= 4 && slices.Equal(args[:3], []string{"repo", "update", "mime"}) && args[3] == "defaults" {
		args = slices.Clone(args)
		args[3] = "set-defaults"
	}
	return args
}

func run(ctx context.Context, args []string, out, diag io.Writer) error {
	root := "."
	async := false
	verbose := false
	for len(args) > 0 {
		switch args[0] {
		case "--async":
			async = true
			args = args[1:]
		case "-v", "--verbose":
			verbose = true
			args = args[1:]
		case "-C":
			if len(args) < 2 || args[1] == "" {
				return errors.New("-C needs a worktree path")
			}
			root, args = args[1], args[2:]
		default:
			goto parsed
		}
	}
parsed:
	if verbose {
		write := func(s string) { fmt.Fprintln(diag, time.Now().Format("15:04:05.000"), s) }
		ctx = engine.WithTrace(ctx, write)
		start := time.Now()
		write(fmt.Sprintf("Running command in %s", root))
		defer func() { write(fmt.Sprintf("Elapsed %s", time.Since(start).Round(time.Millisecond))) }()
	}
	if len(args) == 0 || args[0] == "help" {
		if len(args) != 0 {
			args = args[1:]
		}
		msg, err := help(args)
		fmt.Fprint(out, msg)
		return err
	}
	args = canonicalArgs(args)
	if slices.Equal(args, []string{"repo", "stage"}) {
		args = append(args, "list")
	}
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Fprintln(out, "muh-disk", version.Name)
		return nil
	}
	parts := 2
	if args[0] == "whoami" || args[0] == "version" {
		parts = 1
	}
	nested := len(args) >= 2 && args[0] == "repo" && repoResource(args[1])
	if nested {
		parts = 3
	}
	settingsGroup := len(args) >= 3 && args[0] == "repo" && args[1] == "update" && (args[2] == "mime" || args[2] == "schedule")
	if settingsGroup {
		parts = 4
	}
	helpArgs := args
	if nested && len(args) >= parts && args[1] == "blob" && args[2] == "pull" {
		if marker := slices.Index(args[parts:], "--"); marker >= 0 {
			helpArgs = args[:parts+marker]
			args = append(slices.Clone(helpArgs), args[parts+marker+1:]...)
		}
	}
	if nested && len(args) >= parts && args[1] == "stage" && args[2] == "remove" {
		if marker := slices.Index(args[parts:], "--"); marker >= 0 {
			helpArgs = args[:parts+marker]
		}
	}
	for i, arg := range helpArgs {
		if arg == "--help" || arg == "-h" {
			msg, err := help(helpArgs[:min(i, parts)])
			fmt.Fprint(out, msg)
			return err
		}
	}
	if len(args) < parts {
		if len(args) == 1 && args[0] == "repo" {
			fmt.Fprint(out, repoOverview)
			return nil
		}
		msg, err := help(args)
		fmt.Fprint(out, msg)
		return err
	}
	name := strings.Join(args[:parts], " ")
	cmd, ok := lookup(name)
	if !ok {
		return fmt.Errorf("unknown command %q; run muh-disk --help", name)
	}
	params := args[parts:]
	if async {
		if nested {
			args = args[1:]
		}
		if _, err := parseBackground(args); err != nil {
			return err
		}
		root, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		addr, err := controlAddress(root)
		if err != nil {
			return err
		}
		reply, served, err := localRequest(ctx, addr, append([]string{"background"}, args...))
		if err != nil {
			return err
		}
		if !served {
			return errors.New("start the repository daemon with muh-disk daemon run before using --async")
		}
		return consume(out, reply)
	}
	bootStatus := name == "daemon status" && len(params) > 0 && params[0] == "--boot"
	if name == "daemon install" || name == "daemon uninstall" || bootStatus {
		if bootStatus {
			params = params[1:]
		}
		options, err := parseBootOptions(params)
		if err != nil {
			return fmt.Errorf("%w\nUsage: muh-disk %s %s", err, name, cmd.args)
		}
		return bootCommand(ctx, args[1], options, out, diag)
	}
	if name == "daemon run" && len(params) == 1 && params[0] == "--all" {
		return serveRegistry(ctx, diag, 3*time.Second)
	}
	if name == "repo update" && len(params) == 1 && strings.HasPrefix(params[0], "--port=") {
		params = []string{"--port", strings.TrimPrefix(params[0], "--port=")}
		args = append(slices.Clone(args[:parts]), params...)
	}
	if name == "repo list" && len(params) == 0 {
		msg, err := listRepos()
		printOutput(out, msg)
		return err
	}
	var forceDelete bool
	var create setup
	var err error
	switch name {
	case "repo create":
		create, err = parseSetup(params)
		if err == nil && create.path != "" {
			root = joinRoot(root, create.path)
		}
	case "repo delete":
		var path string
		for _, value := range params {
			switch {
			case value == "--force" && !forceDelete:
				forceDelete = true
			case value != "" && !strings.HasPrefix(value, "-") && path == "":
				path = value
			default:
				err = errors.New("expected at most one path and one --force")
			}
		}
		if path != "" {
			root = joinRoot(root, path)
		}
		args = []string{"repo", "delete"}
	case "repo open":
		if len(params) > 1 {
			err = errors.New("expected at most one worktree path")
		} else if len(params) == 1 {
			root = joinRoot(root, params[0])
		}
	default:
		err = checkArgs(cmd, params)
	}
	if err != nil {
		return fmt.Errorf("%w\nUsage: muh-disk %s", err, strings.TrimSpace(name+" "+cmd.args))
	}
	// The engine and the daemon wire protocol use resource + verb.
	if nested {
		args = args[1:]
	}
	if settingsGroup {
		args = slices.Clone(args[2:])
		if name == "repo update mime set-defaults" {
			args[1] = "defaults"
		}
	}
	if name == "repo peer pair" && !strings.Contains(params[0], "#") {
		invite, err := confirmPeer(ctx, params[0], diag)
		if err != nil {
			return err
		}
		args = []string{"peer", "pair", invite}
	}
	if name == "repo peer remove" {
		if peer, err := content.ParseInvitation(params[0]); err == nil {
			args = []string{"peer", "remove", peer.ID}
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	if forceDelete {
		message, err := forgetRegistration(ctx, root)
		printOutput(out, message)
		return err
	}
	address, err := controlAddress(root)
	if err != nil {
		return err
	}
	if name == "daemon run" {
		return daemon(ctx, root, address, diag, nil)
	}
	if name == "daemon status" || name == "daemon stop" {
		reply, served, err := localRequest(ctx, address, args)
		if err != nil {
			return err
		}
		if !served {
			if name == "daemon stop" {
				return nil
			}
			return fmt.Errorf("daemon is stopped for %s", root)
		}
		return consume(out, reply)
	}
	changePort := name == "repo update" && len(params) == 2 && params[0] == "--port"
	if name == "repo open" || name == "repo create" || name == "repo delete" || changePort {
		lock, err := lockEnrollments(ctx)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	reply, lock, err := connectOrLock(ctx, address, args)
	if err != nil {
		return err
	}
	if lock != nil {
		if write := engine.TraceSink(ctx); write != nil {
			write("Opened repository for standalone execution")
		}
		defer lock.Close()
		switch name {
		case "repo create":
			roots, readErr := registeredRoots()
			if readErr != nil {
				return readErr
			}
			err = engine.CreateWithRegistry(root, create.name, create.port, create.ttl, roots)
			if err == nil {
				reply.Output = "Enrolled " + root
			}
		case "repo open":
			var e *engine.Engine
			e, err = engine.Open(root)
			if err == nil {
				err = e.Close()
				reply.Output = "Opened " + root
			}
		default:
			if changePort {
				roots, err := registeredRoots()
				if err != nil {
					return err
				}
				port, _ := strconv.Atoi(params[1]) // checkArgs accepts a number or "auto" (zero).
				if err = engine.SetListenPort(root, port, roots); err != nil {
					return err
				}
				if port == 0 {
					reply.Output = "Assigned an available listen port. Run muh-disk whoami --details for this repo’s new pairing address."
				} else {
					reply.Output = fmt.Sprintf("Listen port set to %d. Update this device’s address on its peers.", port)
				}
				break
			}
			e, openErr := engine.Open(root)
			if openErr != nil {
				if name == "repo delete" && errors.Is(openErr, os.ErrNotExist) {
					return fmt.Errorf("%w; use repo delete --force with the path from repo list", openErr)
				}
				return openErr
			}
			reply.Output, err = e.Do(ctx, args...)
			err = errors.Join(err, e.Close())
		}
	}
	if err != nil {
		printOutput(out, reply.Output)
		return err
	}
	if err := consume(out, reply); err != nil {
		return err
	}
	switch name {
	case "repo create", "repo open", "repo delete":
		if err := register(root, name != "repo delete"); err != nil {
			return fmt.Errorf("repo operation completed; updating the local path list failed: %w", err)
		}
	}
	return nil
}

func confirmPeer(ctx context.Context, address string, diag io.Writer) (string, error) {
	if _, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS); err != nil {
		return "", errors.New("pairing by IP needs interactive fingerprint confirmation; paste the full HOST:PORT#ID from the peer's whoami --details instead")
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(strings.Trim(address, "[]"), strconv.Itoa(engine.DefaultPort))
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	peer, err := content.ProbePeer(probeCtx, address)
	cancel()
	if err != nil {
		return "", fmt.Errorf("read peer identity: %w", err)
	}
	fmt.Fprintf(diag, "Peer %s fingerprint:\n%s\nCompare this with whoami on the other device. Trust this peer? [y/N] ", peer.Label(), peer.ID)
	reply := make(chan string, 1)
	go func() {
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		reply <- strings.ToLower(strings.TrimSpace(answer))
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case answer := <-reply:
		if answer != "y" && answer != "yes" {
			return "", errors.New("pairing cancelled")
		}
	}
	return peer.ListEntry(), nil
}

func joinRoot(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func printOutput(w io.Writer, text string) {
	if text != "" {
		fmt.Fprint(w, text)
		if !strings.HasSuffix(text, "\n") {
			fmt.Fprintln(w)
		}
	}
}

func consume(out io.Writer, r result) error {
	printOutput(out, r.Output)
	if r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
}

type setup struct {
	name string
	path string
	port int
	ttl  string
}

func parseSetup(args []string) (setup, error) {
	host, err := os.Hostname()
	if err != nil {
		return setup{}, err
	}
	s := setup{name: host, ttl: "full"}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		key, value, hasValue := strings.Cut(arg, "=")
		switch key {
		case "--device", "--port", "--original-ttl", "-device", "-port":
			if !hasValue {
				i++
				if i >= len(args) {
					return s, fmt.Errorf("missing value for %s", key)
				}
				value = args[i]
			}
			switch key {
			case "--device", "-device":
				if strings.TrimSpace(value) == "" {
					return s, errors.New("empty device label")
				}
				s.name = value
			case "--original-ttl":
				if strings.TrimSpace(value) == "" {
					return s, errors.New("empty original TTL; use full, 7d or none")
				}
				s.ttl = value
			case "--port", "-port":
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 || n > 65535 {
					return s, errors.New("port must be between 1 and 65535")
				}
				s.port = n
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return s, fmt.Errorf("unknown option %q", arg)
			}
			if s.path != "" || arg == "" {
				return s, errors.New("expected one worktree path")
			}
			s.path = arg
		}
	}
	return s, nil
}

func checkArgs(cmd usage, params []string) error {
	switch cmd.name {
	case "daemon status":
		if len(params) != 0 {
			return errors.New("expected no arguments or --boot")
		}
	case "daemon run":
		if len(params) != 0 {
			return errors.New("expected no arguments or --all")
		}
	case "whoami", "repo peer list":
		if len(params) != 0 && !slices.Equal(params, []string{"--details"}) {
			return errors.New("expected no arguments or --details")
		}
	case "repo stage list", "repo stage remove", "repo job list", "repo blob list", "repo blob pull":
		// Selection is resolved against the committed catalog by the engine.
		return nil
	case "repo status":
		if len(params) > 0 && !slices.Equal(params, []string{"--summary"}) {
			return errors.New("expected no arguments or --summary")
		}
	case "repo commit":
		return pairs(params, "--delete", "--restore")
	case "repo update":
		if len(params) == 1 && !strings.HasPrefix(params[0], "-") {
			return nil
		}
		if len(params) == 2 && params[0] == "--port" {
			if params[1] == "auto" {
				return nil
			}
			n, err := strconv.Atoi(params[1])
			if err == nil && n >= 1 && n <= 65535 {
				return nil
			}
			return errors.New("port must be between 1 and 65535")
		}
		return pairs(params, "--device", "--original-ttl", "--mime", "--min-bytes", "--schedule")
	case "repo rules":
		return pairs(params, "--mime", "--min-bytes", "--original-ttl")
	case "repo update mime update":
		if len(params) != 2 {
			return errors.New("expected the current rule and its replacement")
		}
	case "repo resolve":
		if len(params) != 2 || (params[1] != "local" && params[1] != "peer") {
			return errors.New("choose ID and either local or peer")
		}
	default:
		expected := 0
		if cmd.args != "" {
			expected = 1
		}
		if len(params) != expected {
			return fmt.Errorf("expected %d argument(s), got %d", expected, len(params))
		}
	}
	return nil
}

func pairs(args []string, keys ...string) error {
	for i := 0; i < len(args); i += 2 {
		if !slices.Contains(keys, args[i]) || i+1 >= len(args) {
			return fmt.Errorf("expected %s followed by a value", strings.Join(keys, " or "))
		}
	}
	return nil
}

func daemon(ctx context.Context, root string, addr *net.UnixAddr, diag io.Writer, onStop func()) error {
	lock, err := lockRepo(addr)
	if errors.Is(err, syscall.EADDRINUSE) {
		return errRepoBusy
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	e, err := engine.Open(root)
	if err != nil {
		return err
	}
	defer e.Close()
	peerListener, err := e.Listen(ctx)
	if err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		peerListener.Close()
		return err
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	diag = &daemonLog{w: diag}
	wakeWork := make(chan struct{}, 1)
	serveDone := make(chan error, 1)
	go func() { serveDone <- e.ServeListener(ctx, peerListener) }()
	var workers sync.WaitGroup
	var stopped sync.Once
	workers.Add(3)
	go func() {
		defer workers.Done()
		serveLocal(ctx, ln, func(ctx context.Context, args []string) result {
			switch {
			case len(args) > 0 && args[0] == "background":
				req, err := parseBackground(args[1:])
				if err == nil {
					err = e.QueueWork(req)
				}
				if err != nil {
					return result{Error: err.Error()}
				}
				select {
				case wakeWork <- struct{}{}:
				default:
				}
				return result{Output: "Queued " + req.Action + ". See repo status --summary and repo job list."}
			case len(args) == 2 && args[0] == "daemon" && args[1] == "status":
				return result{Output: daemonPID()}
			case len(args) == 2 && args[0] == "daemon" && args[1] == "stop":
				if onStop != nil {
					stopped.Do(onStop)
				}
				cancel()
				return result{Output: "Stopping daemon"}
			case len(args) == 4 && args[0] == "repo" && args[1] == "update" && args[2] == "--port":
				return result{Error: "stop the daemon for this repository before changing its listen port"}
			case len(args) >= 2 && args[0] == "repo" && args[1] == "create":
				return result{Error: "this worktree is already open"}
			case len(args) >= 2 && args[0] == "repo" && args[1] == "open":
				if err := e.CheckIdentity(); err != nil {
					if onStop != nil {
						// Let --all reacquire this path on its next registry pass.
						cancel()
						return result{Error: err.Error() + ". The supervisor is reopening this path. Retry repo open."}
					}
					return result{Error: err.Error() + ". Run daemon stop, then repo open to use the current worktree."}
				}
				return result{Output: "Opened " + root}
			}
			text, err := e.Do(ctx, args...)
			if err != nil {
				return result{Output: text, Error: err.Error()}
			}
			if len(args) == 2 && args[0] == "repo" && args[1] == "delete" {
				cancel()
			}
			return result{Output: text}
		})
	}()
	go func() {
		defer workers.Done()
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			if onStop != nil && e.CheckIdentity() != nil {
				cancel()
				return
			}
			if err := e.RunScheduled(ctx, time.Now()); err != nil && ctx.Err() == nil {
				fmt.Fprintln(diag, "Scheduled work:", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	go func() {
		defer workers.Done()
		timer := time.NewTicker(5 * time.Second)
		defer timer.Stop()
		lastError := ""
		for {
			if err := e.Tick(ctx); err != nil && ctx.Err() == nil {
				if err.Error() != lastError {
					fmt.Fprintln(diag, "Pending work:", err)
				}
				lastError = err.Error()
			} else {
				lastError = ""
			}
			select {
			case <-ctx.Done():
				return
			case <-wakeWork:
			case <-timer.C:
			}
		}
	}()
	fmt.Fprintln(diag, "Serving", root)
	err = <-serveDone
	cancel()
	workers.Wait()
	if errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func parseBackground(args []string) (engine.WorkRequest, error) {
	var req engine.WorkRequest
	if len(args) >= 2 {
		switch strings.Join(args[:2], " ") {
		case "repo fetch", "repo push", "repo sync":
			if len(args) == 2 {
				req.Action = args[1]
				return req, nil
			}
		case "blob pull":
			req.Action = "pull"
			req.Selectors = args[2:]
			return req, nil
		case "repo commit":
			req.Action = "commit"
			for i := 2; i < len(args); i++ {
				switch args[i] {
				case "--receive":
					req.Action = "commit and receive"
				case "--delete", "--restore":
					if i+1 == len(args) {
						return req, fmt.Errorf("%s needs a relative path", args[i])
					}
					if args[i] == "--delete" {
						req.Deletes = append(req.Deletes, args[i+1])
					} else {
						req.Restores = append(req.Restores, args[i+1])
					}
					i++
				default:
					return req, fmt.Errorf("unknown background commit option %q", args[i])
				}
			}
			return req, nil
		}
	}
	return req, errors.New("use --async with repo fetch, repo push, repo sync, repo commit [--receive], or repo blob pull")
}
