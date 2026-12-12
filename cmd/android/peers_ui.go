//go:build android

package main

import (
	"context"
	"gioui.org/widget"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/layout"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) openDevices() {
	if p.host == nil {
		return
	}
	p.current = nil
	p.device.SetText(p.host.Name())
	p.goTo("Devices")
}

func (p *panel) creationPeers() {
	if p.host == nil {
		return
	}
	peers := p.host.Peers()
	if len(peers) == 0 {
		return
	}
	p.label("Share with")
	for _, peer := range peers {
		key := "share/" + peer.ID
		if p.selects[key] == nil {
			p.selects[key] = new(widget.Bool)
		}
		p.rows = append(p.rows, material.CheckBox(p.th, p.selects[key], peer.Label()).Layout)
	}
}

func (p *panel) peerRows(r *replica.Repo) {
	if p.host == nil {
		return
	}
	peers := r.Config().Peers
	if len(peers) > 0 {
		p.label("Shared with")
		var items []tile
		for i, peer := range peers {
			items = append(items, navTile("peer/"+peer.ID, peer.Label(), indexedVisual(peerVisual, i), func() {
				p.peer = peer
				p.goTo("Peer details")
			}))
		}
		p.tiles(items...)
	}
	var choices []tile
	for i, peer := range p.host.Peers() {
		if slices.Contains(peers, peer) {
			continue
		}
		choices = append(choices, workTile("share/"+peer.ID, peer.Label(), indexedVisual(addPeerVisual, i), func() {
			p.action(func() error {
				if err := r.Share(peer.ID, true); err != nil {
					return err
				}
				return updateSyncJob()
			})
		}))
	}
	if len(choices) > 0 {
		p.label("Share with")
		p.tiles(choices...)
	}
	if len(peers) > 0 {
		p.label("On the other device, open Devices, select this device and tap Find shares.")
	}
	p.tiles(navTile("devices", "Devices", deviceVisual, p.openDevices))
}

func (p *panel) deviceRows() {
	h := p.host
	invite, status := h.Invitation()
	p.rows = append(p.rows, func(g G) D { return p.replicaTile(g, invite, status) })
	p.input(&p.device, "Device name")
	p.addButton("rename", "Save device name", func() {
		name := p.device.Text()
		p.action(func() error {
			if err := h.Rename(name); err != nil {
				return err
			}
			p.journal.Add("", "result", "Saved device name")
			return nil
		})
	})
	var items []tile
	for i, peer := range h.Peers() {
		items = append(items, navTile("device/"+peer.ID, peer.Label(), indexedVisual(peerVisual, i), func() {
			p.peer = peer
			p.offers = nil
			p.goTo("Device details")
		}))
	}
	if len(items) > 0 {
		p.label("Paired devices")
		p.tiles(items...)
	}
	p.label("Exchange invitations once on both devices. Pairing grants no repository access.")
	p.input(&p.peerName, "Device label")
	p.input(&p.invitation, "Device invitation")
	p.tiles(workTile("pair", "Pair device", addPeerVisual, func() {
		invite, name := p.invitation.Text(), p.peerName.Text()
		p.action(func() error {
			if err := h.Pair(name, invite); err != nil {
				return err
			}
			p.journal.Add("", "result", "Saved device · "+name)
			p.completed <- func() {
				if p.invitation.Text() == invite && p.peerName.Text() == name {
					p.invitation.SetText("")
					p.peerName.SetText("")
				}
			}
			return updateSyncJob()
		})
	}))
}

func (p *panel) deviceDetails() {
	peer := p.peer
	h := p.host
	p.label(peer.Label())
	p.tiles(workTile("discover", "Find shares", refreshVisual, func() {
		p.action(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			offers, err := h.Offers(ctx, peer.ID)
			if err != nil {
				return err
			}
			p.completed <- func() {
				if p.page == "Device details" && p.peer.ID == peer.ID {
					p.offers = offers
				}
			}
			return nil
		})
	}))
	if p.offers != nil && len(p.offers) == 0 {
		p.label("No repositories shared with this device.")
	}
	for _, offer := range p.offers {
		var existing *replica.Repo
		for _, repo := range p.repos {
			if repo.Config().RepositoryID == offer.ID {
				existing = repo
				break
			}
		}
		if existing != nil {
			p.navButton("open/"+offer.ID, "Open "+existing.Config().Name, func() { p.current = existing; p.goTo("Peers") })
			continue
		}
		p.navButton("receive/"+offer.ID, "Accept "+offer.Name+" · "+offer.ID[:8], func() {
			p.chooseFolder(false, "", "")
			p.incoming = &incomingShare{from: peer, offer: offer}
			p.folder.SetText(filepath.Join(p.volume, offer.Name))
		})
	}
	p.peerDetails(nil)
}

func (p *panel) replicaTile(g G, invite, status string) D {
	b := p.click("this-replica")
	value := invite
	if value == "" {
		value = status
	}
	if b.Clicked(g) && invite != "" {
		g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(value))})
		p.log("result", "Copied device invitation")
	}
	g.Constraints.Min.X = g.Constraints.Max.X
	style := material.ButtonLayout(p.th, b)
	style.Background, style.CornerRadius = deviceVisual.background, 0
	return style.Layout(g, func(g G) D {
		g.Constraints.Min.X = g.Constraints.Max.X
		return layout.UniformInset(12).Layout(g, func(g G) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(g,
				layout.Rigid(func(g G) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(g,
						layout.Rigid(func(g G) D { return iconAt(g, deviceVisual.icon, 24) }),
						layout.Rigid(layout.Spacer{Width: 8}.Layout),
						layout.Rigid(material.Body1(p.th, "This device").Layout),
					)
				}),
				layout.Rigid(layout.Spacer{Height: 6}.Layout),
				layout.Rigid(material.Body2(p.th, value).Layout),
			)
		})
	})
}

func (p *panel) copyButton(g G, id, label, value string) D {
	return p.activeButton(g, id, label, func() {
		g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(value))})
	})
}

func (p *panel) peerDetails(r *replica.Repo) {
	peer := p.peer
	for _, field := range []struct{ name, value string }{
		{"Name", peer.Name}, {"Address", peer.Address}, {"Fingerprint", peer.ID},
	} {
		p.rows = append(p.rows, func(g G) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(g,
				layout.Flexed(1, func(g G) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(g,
						layout.Rigid(material.Caption(p.th, field.name).Layout),
						layout.Rigid(material.Body1(p.th, field.value).Layout))
				}),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(func(g G) D {
					return p.copyButton(g, "copy-peer/"+field.name, "Copy", field.value)
				}))
		})
	}
	p.rows = append(p.rows, func(g G) D {
		return p.copyButton(g, "copy-peer-invitation", "Copy invitation", peer.Address+"#"+peer.ID)
	})
	if r == nil {
		if p.confirm != "unpair" {
			p.addButton("unpair", "Unpair device", func() { p.confirm = "unpair" })
			return
		}
		p.label("Stop sharing all repositories with this device? Existing copies stay on both devices.")
		p.addButton("confirm-unpair", "Confirm unpair", func() {
			p.action(func() error {
				if err := p.host.Unpair(peer.ID); err != nil {
					return err
				}
				p.journal.Add("", "result", "Unpaired "+peer.Label())
				p.completed <- func() {
					if p.page == "Device details" && p.peer.ID == peer.ID {
						p.goTo("Devices")
					}
				}
				return updateSyncJob()
			})
		})
		return
	}
	p.addButton("remove-peer", "Stop sharing", func() {
		p.action(func() error {
			if err := r.Share(peer.ID, false); err != nil {
				return err
			}
			p.completed <- func() {
				if p.current == r && p.page == "Peer details" && p.peer.ID == peer.ID {
					p.goTo("Peers")
				}
			}
			return updateSyncJob()
		})
	})
}
