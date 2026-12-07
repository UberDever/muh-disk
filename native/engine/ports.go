package engine

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// Enrollments keep the actual port in each repo; the device registry contains
// only worktree paths. Detached and removed worktrees no longer reserve ports.
func reservePort(exclude string, requested int, registered []string) (net.Listener, error) {
	used := make(map[int]string)
	for _, root := range registered {
		canonical, statePath, err := location(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read registered repo %q: %w", root, err)
		}
		if canonical == exclude {
			continue
		}
		s, err := readRecord(statePath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read registered repo %q: %w", root, err)
		}
		if !s.Detached {
			used[s.Port] = canonical
		}
	}
	start, end := DefaultPort, 65535
	if requested != 0 {
		start, end = requested, requested
	}
	for port := start; port <= end; port++ {
		if root, found := used[port]; found {
			if requested != 0 {
				return nil, fmt.Errorf("port %d is already assigned to %q; choose another port", port, root)
			}
			continue
		}
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
		if err == nil {
			return ln, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) || requested != 0 {
			return nil, fmt.Errorf("cannot listen on port %d: %w", port, err)
		}
	}
	return nil, fmt.Errorf("no available listener port at or above %d", DefaultPort)
}

// SetListenPort updates only the selected repo's private installation state.
// Zero requests automatic reassignment. The caller must stop its repo engine
// and serialize against new enrollments.
func SetListenPort(root string, requested int, registered []string) error {
	if requested < 0 || requested > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	canonical, statePath, err := location(root)
	if err != nil {
		return err
	}
	s, err := readRecord(statePath)
	if err != nil {
		return err
	}
	ln, err := reservePort(canonical, requested, registered)
	if err != nil {
		return err
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if s.Port == port {
		return nil
	}
	s.Port = port
	return atomicRecord(statePath, s)
}
