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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/engine"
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

func run(ctx context.Context, args []string, out, diag io.Writer) error {
	root := "."
	if len(args) > 0 && args[0] == "-C" {
		if len(args) < 2 || args[1] == "" {
			return errors.New("-C needs a worktree path")
		}
		root, args = args[1], args[2:]
	}
	if len(args) == 0 || args[0] == "help" {
		if len(args) != 0 {
			args = args[1:]
		}
		msg, err := help(args)
		fmt.Fprint(out, msg)
		return err
	}
	for i, arg := range args {
		if arg == "--help" || arg == "-h" {
			msg, err := help(args[:i])
			fmt.Fprint(out, msg)
			return err
		}
	}
	parts := 2
	if args[0] == "whoami" {
		parts = 1
	}
	if len(args) < parts {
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
	if name == "repo list" && len(params) == 0 {
		msg, err := listRepos()
		printOutput(out, msg)
		return err
	}
	var create setup
	var err error
	switch name {
	case "repo create":
		create, err = parseSetup(params)
		if err == nil && create.path != "" {
			root = joinRoot(root, create.path)
		}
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
	if name == "peer pair" && !strings.Contains(params[0], "#") {
		invite, err := confirmPeer(ctx, params[0], diag)
		if err != nil {
			return err
		}
		args = []string{"peer", "pair", invite}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	address, err := controlAddress(root)
	if err != nil {
		return err
	}
	if name == "daemon run" {
		return daemon(ctx, root, address, diag)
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
	reply, lock, err := connectOrLock(ctx, address, args)
	if err != nil {
		return err
	}
	if lock != nil {
		defer lock.Close()
		switch name {
		case "repo create":
			err = engine.CreateWithTTL(root, create.name, create.port, create.ttl)
			reply.Output = "Enrolled " + root
		case "repo open":
			var e *engine.Engine
			e, err = engine.Open(root)
			if err == nil {
				err = e.Close()
				reply.Output = "Opened " + root
			}
		default:
			e, openErr := engine.Open(root)
			if openErr != nil {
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
		return "", errors.New("pairing by IP needs interactive fingerprint confirmation; paste the full HOST:PORT#ID from the peer's whoami instead")
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(strings.Trim(address, "[]"), strconv.Itoa(engine.DefaultPort))
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	id, err := content.Probe(probeCtx, address)
	cancel()
	if err != nil {
		return "", fmt.Errorf("read peer identity at %s: %w", address, err)
	}
	fmt.Fprintf(diag, "Peer %s fingerprint:\n%s\nCompare this with whoami on the other device. Trust this peer? [y/N] ", address, id)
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
	return address + "#" + id, nil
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
	s := setup{name: host, port: 4771, ttl: "full"}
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
	case "repo commit":
		return pairs(params, "--delete", "--restore")
	case "repo rules":
		return pairs(params, "--mime", "--min-bytes", "--original-ttl")
	case "mime update":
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
		ok := false
		for _, k := range keys {
			if args[i] == k {
				ok = true
				break
			}
		}
		if !ok || i+1 >= len(args) {
			return fmt.Errorf("expected %s followed by a value", strings.Join(keys, " or "))
		}
	}
	return nil
}

func daemon(ctx context.Context, root string, addr *net.UnixAddr, diag io.Writer) error {
	lock, err := lockRepo(addr)
	if errors.Is(err, syscall.EADDRINUSE) {
		return errors.New("this repository is busy; check daemon status")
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
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- e.Serve(ctx) }()
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		serveLocal(ctx, ln, func(args []string) result {
			switch {
			case len(args) == 2 && args[0] == "daemon" && args[1] == "status":
				return result{Output: daemonPID()}
			case len(args) == 2 && args[0] == "daemon" && args[1] == "stop":
				cancel()
				return result{Output: "Stopping daemon"}
			case len(args) >= 2 && args[0] == "repo" && args[1] == "create":
				return result{Error: "this worktree is already open"}
			case len(args) >= 2 && args[0] == "repo" && args[1] == "open":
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
