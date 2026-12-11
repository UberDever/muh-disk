package main

import (
	"encoding/json"
	"fmt"
	"github.com/UberDever/muh-disk/internal/replica"
	"maps"
	"slices"
	"time"
)

func readPlatform() map[string]any {
	raw, err := deviceAccess("")
	var out map[string]any
	if err == nil {
		err = json.Unmarshal([]byte(raw), &out)
	}
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return out
}
func (p *panel) readAccess() {
	p.action(func() error {
		report := readPlatform()
		p.completed <- func() { p.access = report }
		if report["error"] != nil {
			return fmt.Errorf("Android access: %v", report["error"])
		}
		return nil
	})
}
func (p *panel) permissionRows() {
	for _, row := range [][3]string{{"storage", "Shared storage", "Shared storage"}, {"network", "Network permission", "Network permission"}, {"battery", "Unrestricted battery use", "Battery optimization"}, {"updates", "Install app updates", "Install updates"}} {
		value, ok := p.access[row[2]]
		if !ok {
			value = "Unavailable"
		}
		p.label(fmt.Sprintf("%s · %v", row[2], value))
		p.addButton("grant-"+row[0], row[1], func() { p.action(func() error { _, err := deviceAccess(row[0]); return err }) })
	}
	p.addButton("refresh-access", "Refresh status", p.readAccess)
}
func deviceSnapshot(dir string) []byte {
	snapshot := map[string]any{"capturedUTC": time.Now().UTC(), "appVersion": versionName, "platform": readPlatform()}
	deviceRepos.mu.Lock()
	defer deviceRepos.mu.Unlock()
	var repos []map[string]any
	if dir == "" {
		snapshot["repositories"] = "Unavailable"
	} else {
		attached, other, err := replica.ReadRegistrations(dir)
		if err != nil {
			snapshot["repositories"] = "Unavailable: " + err.Error()
		} else {
			maps.Copy(attached, other)
			for _, root := range slices.Sorted(maps.Keys(attached)) {
				r := deviceRepos.live[root]
				if r == nil && deviceRepos.windows[root] != nil {
					r = deviceRepos.windows[root].repo
				}
				repos = append(repos, replica.Diagnostics(root, attached[root], r))
			}
			snapshot["repositories"] = repos
		}
	}
	b, _ := json.MarshalIndent(snapshot, "", "  ")
	return b
}
