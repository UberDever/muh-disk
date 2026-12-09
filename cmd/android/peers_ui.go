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
	if len(peers) > 0 {
		p.label("Saved peers")
	}
	for _, peer := range peers {
		label := peer.Name
		if label == "" || label == peer.Address {
			label = peer.Address
		} else {
			label += " · " + peer.Address
		}
		p.navButton("peer/"+peer.ID, label, func() {
			p.peer = peer
			p.goTo("Peer details")
		})
	}
	if invite, _ := r.Invitation(); invite != "" {
		p.label("This replica · " + invite)
		p.rows = append(p.rows, func(g G) D {
			return p.copyButton(g, "copy-local-invitation", "Copy invitation", invite)
		})
	}
	p.input(&p.peerName, "Peer name")
	p.input(&p.invitation, "Peer invitation · host:port#fingerprint")
	p.addButton("pair", "Add peer", func() {
		invitation, peerName := p.invitation.Text(), p.peerName.Text()
		addr, id, ok := strings.Cut(strings.TrimSpace(invitation), "#")
		if !ok {
			p.log("error", "Paste the invitation from the other replica")
			return
		}
		name := strings.TrimSpace(peerName)
		if name == "" {
			name = addr
		}
		p.action(func() error {
			if err := r.Peer(replica.Peer{Address: addr, ID: id, Name: name}, false); err != nil {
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
