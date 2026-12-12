//go:build android

package main

import (
	"io"
	"strings"

	"gioui.org/io/clipboard"
	"gioui.org/layout"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) peerRows(r *replica.Repo) {
	peers := r.Config().Peers
	var items []tile
	for i, peer := range peers {
		label := peer.Name
		if label == "" {
			label = peer.Address
		}
		items = append(items, navTile("peer/"+peer.ID, label, indexedVisual(peerVisual, i), func() {
			p.peer = peer
			p.goTo("Peer details")
		}))
	}
	p.tiles(items...)
	invite, status := r.Invitation()
	p.rows = append(p.rows, func(g G) D {
		return p.replicaTile(g, invite, status)
	})
	p.input(&p.peerName, "Peer name")
	p.input(&p.invitation, "Peer invite")
	p.tiles(workTile("pair", "Add peer", addPeerVisual, func() {
		invitation, peerName := p.invitation.Text(), p.peerName.Text()
		p.action(func() error {
			if err := r.PairInvitation(peerName, invitation); err != nil {
				return err
			}
			p.completed <- func() {
				if p.current == r && p.invitation.Text() == invitation && p.peerName.Text() == peerName {
					p.invitation.SetText("")
					p.peerName.SetText("")
				}
			}
			return updateSyncJob()
		})
	}))
}

func (p *panel) replicaTile(g G, invite, status string) D {
	b := p.click("this-replica")
	value := invite
	if value == "" {
		value = status
	}
	if b.Clicked(g) {
		g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(value))})
		p.log("result", "Copied replica information")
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
						layout.Rigid(material.Body1(p.th, "This replica").Layout),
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
		return p.copyButton(g, "copy-peer-invitation", "Copy invitation", r.PeerInvitation(peer))
	})
	p.addButton("remove-peer", "Remove peer", func() {
		p.action(func() error {
			if err := r.Peer(peer, true); err != nil {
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
