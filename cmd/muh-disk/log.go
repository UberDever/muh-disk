//go:build linux && !android

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/UberDever/muh-disk/internal/replica"
)

type loggedError struct{ error }

func printEvent(out io.Writer, e replica.Event, verbose bool) {
	msg, ok := e.Display(verbose)
	if !ok {
		return
	}
	stamp := "15:04:05 UTC"
	if verbose {
		stamp = "02 Jan 15:04:05.000 UTC"
	}
	msg = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, msg)
	fmt.Fprintf(out, "%s · %s · %s\n", e.At.UTC().Format(stamp), e.Level, msg)
}

func savedLogs(private, root string, opt options) (err error) {
	var j replica.Journal
	if err = j.StartDisk(filepath.Join(private, "logs")); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, j.CloseDisk()) }()
	if opt.cmd == "log-export" {
		f, err := os.OpenFile(opt.args[0], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = errors.Join(j.ExportLogs(f, root), f.Close()); err != nil {
			os.Remove(opt.args[0])
			return err
		}
		fmt.Println("Saved logs to", opt.args[0])
		return nil
	}
	if err = j.RestoreHistory(root); err != nil {
		return err
	}
	var events []replica.Event
	if opt.verbose {
		events = j.Events(root, 2000)
	} else {
		events = j.RecentEvents(root)
	}
	if len(events) == 0 {
		fmt.Println("No saved events for this selection.")
	}
	for i := len(events) - 1; i >= 0; i-- {
		printEvent(os.Stdout, events[i], opt.verbose)
	}
	return nil
}

type warningLog struct{ journal *replica.Journal }

func (w warningLog) Write(data []byte) (int, error) {
	w.journal.Add("", "warning", strings.TrimSpace(string(data)))
	return len(data), nil
}
