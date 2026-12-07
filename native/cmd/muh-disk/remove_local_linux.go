package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/engine"
)

// Both phases go to the current repository owner. A daemon can start or stop
// during the prompt; the token still identifies the originally reviewed file.
func removeLocal(ctx context.Context, root string, address *net.UnixAddr, path string, yes bool, in io.Reader, diag, out io.Writer) error {
	path = strings.TrimPrefix(path, "./")
	call := func(args ...string) (string, error) {
		reply, lock, err := connectOrLock(ctx, address, args)
		if err != nil {
			return "", err
		}
		if lock == nil {
			if reply.Error != "" {
				return "", errors.New(reply.Error)
			}
			return reply.Output, nil
		}
		defer lock.Close()
		e, err := engine.Open(root)
		if err != nil {
			return "", err
		}
		msg, err := e.Do(ctx, args...)
		return msg, errors.Join(err, e.Close())
	}
	raw, err := call("repo", "review-local-removal", path)
	if err != nil {
		return err
	}
	var reviewed catalog.LocalRemoval
	if err = json.Unmarshal([]byte(raw), &reviewed); err != nil {
		return fmt.Errorf("read reviewed file: %w", err)
	}
	if reviewed.Path != path {
		return errors.New("reviewed path differs from the requested file")
	}
	if !yes {
		fmt.Fprintf(diag, "Remove %q (%s) from this device? [y/N] ", filepath.Join(root, path), reviewed.Kind)
		answer := make(chan string, 1)
		go func() {
			line, _ := bufio.NewReader(in).ReadString('\n')
			answer <- strings.TrimSpace(line)
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case choice := <-answer:
			if !strings.EqualFold(choice, "yes") && !strings.EqualFold(choice, "y") {
				return errors.New("removal cancelled")
			}
		}
	}
	msg, err := call("repo", "apply-local-removal", raw)
	if err == nil {
		printOutput(out, msg)
	}
	return err
}
