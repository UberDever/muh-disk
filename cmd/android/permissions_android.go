package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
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
	if p.readingAccess {
		return
	}
	p.readingAccess = true
	go func() {
		report := readPlatform()
		p.completed <- func() {
			p.readingAccess = false
			p.access = report
			if err := report["error"]; err != nil {
				p.journal.Add("", "error", fmt.Sprintf("Android access: %v", err))
			}
		}
		p.win.Invalidate()
	}()
}
func (p *panel) permissionRows() {
	var actions []tile
	for _, access := range []struct {
		id, label, reportKey string
		style                tileVisual
	}{
		{"storage", "Shared storage", "Shared storage", storageVisual},
		{"network", "Network permission", "Network permission", networkVisual},
		{"alarms", "Alarms and reminders", "Exact alarms", batteryVisual},
		{"battery", "Unrestricted battery use", "Battery optimization", batteryVisual},
		{"updates", "Install app updates", "Install updates", updateVisual},
	} {
		value, ok := p.access[access.reportKey]
		if !ok {
			value = "Unavailable"
		}
		p.label(fmt.Sprintf("%s · %v", access.reportKey, value))
		actions = append(actions, workTile("grant-"+access.id, access.label, access.style, func() {
			p.action(func() error { _, err := deviceAccess(access.id); return err })
		}))
	}
	p.tiles(actions...)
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
