package gitstore

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReviewedStageKeepsConcurrentGitAdd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires command-line Git")
	}
	for _, mode := range []string{"reviewed", "receipt only"} {
		t.Run(mode, func(t *testing.T) {
			root := repo(t)
			write(t, root, "reviewed", "")
			file := filepath.Join(root, "reviewed")
			check(t, os.Truncate(file, 64<<20))
			write(t, root, "editor", "external version")
			fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			check(t, err)
			defer unix.Close(fd)
			_, err = unix.InotifyAddWatch(fd, file, unix.IN_OPEN)
			check(t, err)
			done := make(chan error, 1)
			go func() {
				if mode == "receipt only" {
					done <- CommitOnly(root, "receipt", []string{"reviewed"})
				} else {
					done <- StageChanges(root, []string{"reviewed"}, nil)
				}
			}()
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			ready, err := unix.Poll(fds, 5000)
			for err == unix.EINTR {
				ready, err = unix.Poll(fds, 5000)
			}
			check(t, err)
			if ready == 0 {
				t.Fatal("timed out waiting for reviewed file hashing")
			}
			check(t, exec.Command("git", "-C", root, "add", "--", "editor").Run())
			check(t, <-done)
			paths, err := Tracked(root)
			check(t, err)
			if !slices.Equal(paths, []string{"editor", "reviewed"}) {
				t.Fatalf("lost staged path: %q", paths)
			}
			if mode == "receipt only" {
				tree, err := exec.Command("git", "-C", root, "ls-tree", "--name-only", "HEAD").Output()
				check(t, err)
				if string(tree) != "reviewed\n" {
					t.Fatalf("receipt commit included other stages: %q", tree)
				}
			}
		})
	}
}
