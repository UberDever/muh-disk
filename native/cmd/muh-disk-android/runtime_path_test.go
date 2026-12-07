package main

import (
	"fmt"
	"net"
	"os"
	"testing"
	"time"
)

func TestRuntimeReplacesMovedRepository(t *testing.T) {
	for _, tc := range []struct {
		name        string
		openMissing bool
	}{
		{"missing_path_observed", true},
		{"replaced_between_opens", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r repoRuntime
			defer r.stopAll()
			root := runtimeRepo(t, availablePort(t))
			old, before := activate(t, &r, root)
			reachable(t, before)
			replacement := runtimeRepo(t, availablePort(t))
			if err := os.Rename(root, root+"-moved"); err != nil {
				t.Fatal(err)
			}
			checkOldStopped := func() {
				t.Helper()
				if old.ctx.Err() == nil {
					t.Fatal("moved repository's session is still active")
				}
				conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", before.Port), time.Second)
				if err == nil {
					conn.Close()
					t.Fatal("moved repository's listener is still reachable")
				}
			}
			if tc.openMissing {
				r.ops.Lock()
				_, _, err := r.open(root, nil)
				r.ops.Unlock()
				if err == nil {
					t.Fatal("opened the missing worktree")
				}
				checkOldStopped()
			}
			if err := os.Rename(replacement, root); err != nil {
				t.Fatal(err)
			}
			current, after := activate(t, &r, root)
			if current == old || after.ID == before.ID {
				t.Fatal("replacement repository inherited the old session or identity")
			}
			checkOldStopped()
			reachable(t, after)
		})
	}
}
