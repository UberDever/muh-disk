package main

import (
	"fmt"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/native/catalog"
)

func (p *panel) setRetentionMode(ttl time.Duration) {
	switch {
	case ttl == 0:
		p.retention.Value = "full"
	case ttl < 0:
		p.retention.Value = "none"
	default:
		p.retention.Value = "duration"
	}
	duration := "7d"
	if ttl > 0 {
		switch {
		case ttl%(24*time.Hour) == 0:
			duration = fmt.Sprintf("%dd", ttl/(24*time.Hour))
		case ttl%time.Hour == 0:
			duration = fmt.Sprintf("%dh", ttl/time.Hour)
		case ttl%time.Minute == 0:
			duration = fmt.Sprintf("%dm", ttl/time.Minute)
		default:
			duration = ttl.String()
		}
	}
	p.originalTTL.SetText(duration)
}
func (p *panel) ttlValue() (string, bool) {
	switch p.retention.Value {
	case "full":
		return "off", true
	case "none":
		return "none", true
	}
	value := strings.ToLower(strings.TrimSpace(p.originalTTL.Text()))
	switch value {
	case "", "off", "full", "none", "0", "0d":
		p.message, p.failed = "Enter a positive duration such as 7d or 12h.", true
		return "", false
	}
	return value, true
}

func (p *panel) retentionForm(g layout.Context) {
	p.heading("Local copy retention")
	p.retention.Update(g)
	for _, mode := range []struct{ id, label string }{
		{"full", "Full · keep local files"},
		{"duration", "Duration · expire after a timer"},
		{"none", "None · expire immediately after staging"},
	} {
		b := material.RadioButton(p.theme, &p.retention, mode.id, mode.label)
		p.rows = append(p.rows, func(g layout.Context) layout.Dimensions {
			if p.busy != "" {
				g = g.Disabled()
			}
			return b.Layout(g)
		})
	}
	switch p.retention.Value {
	case "full":
		p.note("TTL is off. This device keeps completed downloads and records delivery ACKs. Publish metadata to share them.")
	case "duration":
		p.field("Retention period", "7d or 12h", &p.originalTTL)
		p.note("Cleanup removes unchanged local files after the timer expires. Downloads under this policy send no delivery ACK.")
	case "none":
		p.note("Cleanup can remove the unchanged local file as soon as its bytes are safely staged. Downloads under this policy send no delivery ACK.")
	}
}
func (p *panel) receiptPolicy() string {
	switch ttl := p.state.Rules.OriginalTTL; {
	case ttl == 0:
		return "Full retention · this device records a delivery receipt for each completed download."
	case ttl < 0:
		return "Immediate expiry · downloads are temporary and send no delivery receipt."
	default:
		return "Timed retention · downloads are temporary and send no delivery receipt."
	}
}
func (p *panel) hasLocalReceipt(path, cid string, size int64) bool {
	for _, r := range p.state.Receipts {
		if r.Device == p.state.ID && r.Path == path && r.CID == cid && r.Size == size {
			return true
		}
	}
	return false
}

func (p *panel) mimeLink(g layout.Context) {
	p.button(g, "manage-mime", "Manage blob MIME types", false, p.busy == "", func() {
		p.editingMIME = ""
		p.mime.SetText("")
		p.mimeList = nil
		p.goTo("mime")
		p.run("Loading MIME rules…", false, "mime", "list")
	})
}

func (p *panel) mimePage(g layout.Context) {
	p.note("Matching files use blob storage. Set the size threshold separately in Repository settings.")
	if p.editingMIME != "" {
		p.field("Replace "+p.editingMIME, "image/*", &p.mime)
		p.button(g, "update-mime", "Save MIME rule", true, p.busy == "" && strings.TrimSpace(p.mime.Text()) != "", func() {
			p.run("Updating MIME rule…", false, "mime", "update", p.editingMIME, strings.TrimSpace(p.mime.Text()))
		})
		p.button(g, "cancel-mime-edit", "Cancel edit", false, p.busy == "", func() { p.editingMIME = ""; p.mime.SetText("") })
	} else {
		p.field("New MIME rule", "image/* or application/pdf", &p.mime)
		p.button(g, "add-mime", "Add rule", true, p.busy == "" && strings.TrimSpace(p.mime.Text()) != "", func() {
			p.run("Adding MIME rule…", false, "mime", "create", strings.TrimSpace(p.mime.Text()))
		})
	}
	p.heading("Media defaults")
	p.note("New repositories use " + strings.ReplaceAll(catalog.DefaultRules().MIME, ",", ", ") + ".")
	p.act(g, "defaults-mime", "Replace rules with media defaults", false, false, "mime", "defaults")
	p.heading("Current rules")
	if p.busy == "" && len(p.mimeList) == 0 {
		p.note("No MIME rules configured.")
	}
	for _, rule := range p.mimeList {
		p.label(rule, 17, textColor, font.Medium)
		p.button(g, "edit-mime-"+rule, "Edit "+rule, false, p.busy == "", func() {
			p.editingMIME = rule
			p.mime.SetText(rule)
			p.scroll.Position = layout.Position{}
		})
		p.act(g, "remove-mime-"+rule, "Remove "+rule, false, false, "mime", "delete", rule)
	}
}
