package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/UberDever/muh-disk/internal/disk"
	"github.com/UberDever/muh-disk/internal/pairui"
)

const ticketEnv = "MUH_DISK_PAIR_TICKET"

func askpass(args []string) error {
	if len(args) != 1 {
		return errors.New("invalid SSH prompt")
	}
	kind := "secret"
	if os.Getenv("SSH_ASKPASS_PROMPT") == "confirm" || strings.Contains(args[0], "(yes/no") {
		kind = "confirm"
	}
	answer, err := pairui.Ask(os.Getenv(ticketEnv), pairui.Request{Kind: kind, Text: args[0]})
	if err != nil {
		return errors.New("pairing dialog closed")
	}
	if kind == "confirm" && answer != "yes" {
		return errors.New("host verification declined")
	}
	fmt.Fprintln(os.Stdout, answer)
	return nil
}

// Android background commands share the user's active agent, or a socket in
// Termux private storage if the command service did not inherit an agent.
func uiAgent(start bool) error {
	if os.Getenv("SSH_AUTH_SOCK") != "" {
		return nil
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(config, "muh-disk")
	socket := filepath.Join(dir, "ui-agent.sock")
	if err = os.Setenv("SSH_AUTH_SOCK", socket); err != nil || !start {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "ui-agent.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	c, err := net.Dial("unix", socket)
	if err == nil {
		c.Close()
		return nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		if err = os.Remove(socket); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cmd := exec.Command("ssh-agent", "-a", socket, "-s")
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func runUI(args []string, w io.Writer) error {
	// Separate entry point so normal CLI/SSH invocations keep their environment.
	pairing := len(args) > 0 && args[0] == "pair-dialog"
	if err := uiAgent(pairing); err != nil {
		return err
	}
	if !pairing {
		if len(args) == 4 && args[0] == "--repo" && args[2] == "shared-git-trust" {
			switch args[3] {
			case "enable", "remove":
				return disk.SetSharedGitTrust(args[1], args[3] == "enable")
			}
			return errors.New("choose enable or remove")
		}
		if len(args) == 3 && args[0] == "--repo" && args[2] == "sync-now" {
			r, err := disk.Open(args[1])
			if err != nil {
				return err
			}
			summary, err := r.Sync()
			if summary != "" {
				fmt.Fprintln(w, summary)
			}
			if err != nil {
				return err
			}
			if err = r.Transfer(); err != nil {
				return err
			}
			if err = r.Work(); err != nil {
				return err
			}
			jobs, err := r.Jobs()
			if err == nil {
				fmt.Fprint(w, jobs)
			}
			return err
		}
		return run(args, w)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 8192))
	if err != nil || len(raw) == 0 || len(raw) >= 8192 {
		return errors.New("invalid pairing session")
	}
	dir, err := os.MkdirTemp("", "muh-disk-askpass-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	helper := filepath.Join(dir, "muh-disk-askpass")
	if err = os.Symlink(exe, helper); err != nil {
		return err
	}
	for k, v := range map[string]string{ticketEnv: strings.TrimSpace(string(raw)), "SSH_ASKPASS": helper, "SSH_ASKPASS_REQUIRE": "force", "DISPLAY": "muh-disk"} {
		if err = os.Setenv(k, v); err != nil {
			return err
		}
	}
	return run(args[1:], w)
}
