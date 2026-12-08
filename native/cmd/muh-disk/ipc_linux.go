//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

type result struct {
	Trace  string `json:"trace,omitempty"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Worktrees can live on filesystems that do not support either flock or Unix
// socket files. Kernel-owned abstract sockets also disappear on process death.
func controlAddress(root string) (*net.UnixAddr, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// The requested directory may be created by the command. Resolve the
	// nearest existing ancestor, including symlinks in its parent path.
	base := abs
	for {
		resolved, err := filepath.EvalSymlinks(base)
		if err == nil {
			tail, err := filepath.Rel(base, abs)
			if err != nil {
				return nil, err
			}
			return registeredAddress(filepath.Join(resolved, tail)), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(base) == base {
			return nil, err
		}
		base = filepath.Dir(base)
	}
}

func registeredAddress(path string) *net.UnixAddr {
	sum := sha256.Sum256([]byte(path))
	return &net.UnixAddr{Net: "unix", Name: fmt.Sprintf("@muh-disk-%d-%x", os.Geteuid(), sum[:24])}
}

// An abstract socket has no filesystem permissions. Authenticate both the
// client and the server before passing any command or repository information.
func checkLocalUser(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		cred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if int(cred.Uid) != os.Geteuid() {
		return errors.New("local daemon socket belongs to a different user")
	}
	return nil
}

func localRequest(ctx context.Context, address *net.UnixAddr, args []string) (result, bool, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", address.Name)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
			return result{}, false, nil
		}
		return result{}, false, err
	}
	defer conn.Close()
	if err := checkLocalUser(conn.(*net.UnixConn)); err != nil {
		return result{}, true, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	sink := engine.TraceSink(ctx)
	if sink != nil {
		sink("Connected to repository daemon")
		args = append([]string{"--verbose"}, args...)
	}
	if err := json.NewEncoder(conn).Encode(args); err != nil {
		return result{}, true, err
	}
	decoder := json.NewDecoder(conn)
	for {
		var reply result
		if err := decoder.Decode(&reply); err != nil {
			if ctx.Err() != nil {
				return reply, true, ctx.Err()
			}
			return reply, true, fmt.Errorf("read daemon response: %w", err)
		}
		if reply.Trace == "" {
			return reply, true, nil
		}
		if sink != nil {
			sink(reply.Trace)
		}
	}
}

func lockRepo(address *net.UnixAddr) (*net.UnixConn, error) {
	return net.ListenUnixgram("unixgram", &net.UnixAddr{Net: "unixgram", Name: address.Name + "-owner"})
}

// A command arriving during daemon startup waits for its control socket.
// A concurrent standalone command waits for the current one to release its
// handle. Never replay a command after it has reached an existing daemon.
func connectOrLock(ctx context.Context, address *net.UnixAddr, args []string) (result, *net.UnixConn, error) {
	for {
		reply, served, err := localRequest(ctx, address, args)
		if err != nil || served {
			return reply, nil, err
		}
		lock, err := lockRepo(address)
		if err == nil {
			return result{}, lock, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			return result{}, nil, err
		}
		select {
		case <-ctx.Done():
			return result{}, nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Only the process holding the repository ownership lock calls serveLocal.
// Each accepted request gets a single response, including errors from the
// engine. Daemon reads have a bound even if a local process abandons a socket.
func serveLocal(ctx context.Context, listener *net.UnixListener, run func(context.Context, []string) result) {
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var active sync.WaitGroup
	defer active.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		active.Add(1)
		go func() {
			defer active.Done()
			defer conn.Close()
			if err := checkLocalUser(conn); err != nil {
				return
			}
			// Interrupt idle request readers during shutdown, leaving the write
			// side available for the reply to "daemon stop".
			stopRead := context.AfterFunc(ctx, func() { conn.CloseRead() })
			defer stopRead()
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			var args []string
			if err := json.NewDecoder(io.LimitReader(conn, 256<<10)).Decode(&args); err != nil {
				json.NewEncoder(conn).Encode(result{Error: "invalid local command: " + err.Error()})
				return
			}
			// The client keeps its write side open until the reply. A closed
			// connection cancels this invocation, including a wait for the engine.
			conn.SetReadDeadline(time.Time{})
			requestCtx, cancel := context.WithCancel(ctx)
			watched := make(chan struct{})
			go func() {
				defer close(watched)
				// The JSON decoder can leave the encoder's newline on the socket.
				io.Copy(io.Discard, conn)
				cancel()
			}()
			defer func() {
				conn.CloseRead()
				<-watched
			}()
			opCtx := engine.WithTrace(requestCtx, nil)
			encoder := json.NewEncoder(conn)
			if len(args) > 0 && args[0] == "--verbose" {
				args = args[1:]
				opCtx = engine.WithTrace(requestCtx, func(msg string) {
					conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
					_ = encoder.Encode(result{Trace: msg})
				})
			}
			reply := run(opCtx, args)
			conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
			json.NewEncoder(conn).Encode(reply)
		}()
	}
}

func daemonPID() string {
	return "Daemon running (PID " + strconv.Itoa(os.Getpid()) + ")\n"
}
