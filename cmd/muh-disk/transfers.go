//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

type transferRequest struct {
	Folder, Command string
	Paths           []string
	All             bool
}

type transferReply struct {
	Rows  []replica.Transfer
	Count int
	Error string
}

func (q transferRequest) execute(active map[string]*replica.Repo) transferReply {
	r := active[q.Folder]
	if r == nil {
		return transferReply{Error: "no live session for this folder. Use --repo DIR to select an active repository"}
	}
	var reply transferReply
	switch q.Command {
	case "transfer-list", "transfer-watch":
		for _, t := range r.Transfers() {
			if q.Command == "transfer-watch" && t.State == "Queued" {
				reply.Count++
				continue
			}
			if t.State != "Complete" {
				reply.Rows = append(reply.Rows, t)
			}
		}
	case "transfer-cancel", "transfer-retry":
		n, err := r.ControlTransfers(q.Paths, q.All, q.Command == "transfer-retry")
		if err != nil {
			reply.Error = err.Error()
		}
		reply.Count = n
	default:
		reply.Error = "unknown transfer action"
	}
	return reply
}

// Linux limits sockaddr_un paths to 107 bytes. Anchor long paths at the
// already opened private directory and keep it open until the socket closes.
func transferSocket(private string) (string, func(), error) {
	path := filepath.Join(private, "transfer.sock")
	if len(path) < 108 {
		return path, func() {}, nil
	}
	dir, err := os.Open(private)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d/transfer.sock", dir.Fd()), func() { dir.Close() }, nil
}

// Only the process holding cli.lock can publish a socket. The private directory
// protects it and the handler has no operations outside the open repositories.
func serveTransfers(private string, active map[string]*replica.Repo) (func(), error) {
	path, closeDir, err := transferSocket(private)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			closeDir()
		}
	}()
	if fi, statErr := os.Lstat(path); statErr == nil && fi.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			var req transferRequest
			if json.NewDecoder(io.LimitReader(conn, 4<<20)).Decode(&req) == nil {
				json.NewEncoder(conn).Encode(req.execute(active))
			}
			conn.Close()
		}
	}()
	return func() { ln.Close(); <-done; closeDir() }, nil
}

func requestTransfers(ctx context.Context, private string, q transferRequest) (transferReply, error) {
	var reply transferReply
	path, closeDir, err := transferSocket(private)
	if err != nil {
		return reply, err
	}
	defer closeDir()
	conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return reply, fmt.Errorf("transfer session unavailable: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	if err = json.NewEncoder(conn).Encode(q); err != nil {
		return reply, err
	}
	if err = json.NewDecoder(conn).Decode(&reply); err != nil {
		return reply, err
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	return reply, nil
}

func liveTransfer(ctx context.Context, private, shared string, opt options) error {
	q := transferRequest{shared, opt.cmd, opt.args, opt.all}
	var last string
	for {
		reply, err := requestTransfers(ctx, private, q)
		if err != nil {
			if last != "" && errors.Is(err, os.ErrNotExist) {
				fmt.Println("Transfer session ended.")
				return nil
			}
			return err
		}
		switch opt.cmd {
		case "transfer-cancel":
			fmt.Printf("Cancelled %d transfers.\n", reply.Count)
			return nil
		case "transfer-retry":
			fmt.Printf("Queued %d retries.\n", reply.Count)
			return nil
		}
		var b strings.Builder
		if reply.Count > 0 {
			fmt.Fprintf(&b, "%d queued\n", reply.Count)
		}
		if len(reply.Rows) == 0 && reply.Count == 0 {
			b.WriteString("No pending transfers.\n")
		}
		for _, t := range reply.Rows {
			fmt.Fprintf(&b, "%-10s %d/%d bytes  %s", t.State, t.Done, t.Size, t.Path)
			if t.Error != "" {
				fmt.Fprintf(&b, "  %s", t.Error)
			}
			b.WriteByte('\n')
		}
		if current := b.String(); current != last {
			fmt.Print(current)
			last = current
		}
		if opt.cmd != "transfer-watch" {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}
