//go:build android

package main

import (
	"fmt"
	"image"
	"maps"
	"slices"
	"sort"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget/material"
)

func (p *panel) header(g G) D {
	title := p.page
	if p.page == "License" {
		title = p.license.title
	}
	if p.page == "Repository" && p.current != nil {
		title = p.current.Config().Name
	}
	if p.page == "Choose folder" {
		title = "Attach repository"
		if p.incoming != nil {
			title = "Accept repository"
		} else if p.creating {
			title = "Create repository"
		}
	}
	return layout.Inset{Bottom: 8}.Layout(g, func(g G) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(g,
			layout.Rigid(func(g G) D {
				if p.page == guidesTitle && len(p.guides.history) > 0 {
					return p.iconButton(g, "guide-back", "Back", backVisual, p.back)
				}
				if p.landscape {
					return D{}
				}
				return p.iconButton(g, "menu", "Open navigation drawer", menuVisual, func() { p.drawer.Appear(g.Now) })
			}),
			layout.Flexed(1, func(g G) D {
				label := material.H5(p.th, title)
				label.MaxLines = 2
				return label.Layout(g)
			}),
		)
	})
}

func (p *panel) repositories() []tile {
	roots := slices.Sorted(maps.Keys(p.repos))
	names := make(map[string]int, len(roots))
	for _, root := range roots {
		names[p.repos[root].Config().Name]++
	}
	sort.SliceStable(roots, func(i, j int) bool { return p.repos[roots[i]].Config().Name < p.repos[roots[j]].Config().Name })
	var items []tile
	for i, root := range roots {
		repo := p.repos[root]
		label := repo.Config().Name
		if names[label] > 1 {
			label = fmt.Sprintf("%s · %.12s", repo.Folder, repo.Config().RepositoryID)
		}
		style := indexedVisual(repoVisual, i)
		items = append(items, navTile(root, label, style, func() { p.current = repo; p.goTo("Repository") }))
	}
	for i, root := range slices.Sorted(maps.Keys(p.detached)) {
		cfg := p.detached[root]
		items = append(items, navTile(root, cfg.Name+" · detached", indexedVisual(attachVisual, len(roots)+i), func() {
			p.current = nil
			p.chooseFolder(false, root, cfg.Name)
		}))
	}
	return items
}

func (p *panel) guidesTile() tile {
	return navTile("guides", guidesTitle, guidesVisual, func() {
		p.current = nil
		p.goTo(guidesTitle)
	})
}

func (p *panel) homeActions() []tile {
	return []tile{
		navTile("create", "Create repository", createVisual, func() { p.current = nil; p.chooseFolder(true, "", "") }),
		navTile("attach", "Attach repository", attachVisual, func() { p.current = nil; p.chooseFolder(false, "", "") }),
		navTile("devices", "Devices", deviceVisual, p.openDevices),
		p.guidesTile(),
	}
}

func (p *panel) deviceActions() []tile {
	return append(p.homeActions(),
		workTile("update", "Update app", updateVisual, func() {
			if p.current != nil {
				p.current = nil
				p.goTo("Repositories")
			}
			p.action(func() error {
				p.journal.Add("", "result", "Checking GitHub for an app update")
				message, err := checkAppUpdate()
				if err == nil {
					p.journal.Add("", "result", message)
				}
				return err
			})
		}),
		navTile("access", "Grant permissions", accessVisual, func() {
			p.current = nil
			p.goTo("Grant permissions")
			p.readAccess()
		}),
		navTile("about", "About", aboutVisual, func() {
			p.current = nil
			p.goTo("About")
		}),
	)
}

func (p *panel) repositoryList() {
	if p.loading {
		p.label("Opening repositories…")
		return
	}
	if p.root == "" {
		p.addButton("retry-open", "Retry opening repositories", func() {
			p.loading = true
			go p.loadRepositories()
		})
		p.tiles(p.guidesTile())
		return
	}
	items := p.repositories()
	if p.landscape {
		if len(items) == 0 {
			p.label("Create or attach a repository to get started.")
		} else {
			p.label("Select a repository.")
		}
		return
	}
	p.tiles(items...)
	p.tiles(p.homeActions()...)
}

func (p *panel) sidePanel(g G) D {
	g.Constraints.Min = g.Constraints.Max
	paint.FillShape(g.Ops, rgb(0x1b262c), clip.Rect{Max: g.Constraints.Max}.Op())
	repositories, actions := p.repositories(), p.deviceActions()
	return layout.Inset{Top: 16, Left: 12, Right: 12}.Layout(g, func(g G) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(g,
			layout.Rigid(func(g G) D {
				return layout.Inset{Left: 8, Bottom: 12}.Layout(g, material.H6(p.th, "Repositories").Layout)
			}),
			layout.Flexed(1, func(g G) D {
				return p.drawerList.Layout(g, len(repositories)+1+len(actions), func(g G, i int) D {
					if i == len(repositories) {
						return layout.Inset{Top: 8, Bottom: 8}.Layout(g, func(g G) D {
							sz := image.Pt(g.Constraints.Max.X, g.Dp(1))
							paint.FillShape(g.Ops, rgb(0x42515a), clip.Rect{Max: sz}.Op())
							return D{Size: sz}
						})
					}
					var item tile
					if i < len(repositories) {
						item = repositories[i]
					} else {
						item = actions[i-len(repositories)-1]
						if (item.id == "create" || item.id == "attach" || item.id == "devices") && p.root == "" {
							g = g.Disabled()
						}
					}
					if item.requiresIdle && p.busy {
						g = g.Disabled()
					}
					b := p.click("drawer/" + item.id)
					if b.Clicked(g) && g.Enabled() {
						if !p.landscape {
							p.drawer.Disappear(g.Now)
						}
						p.full = false
						item.action()
						g.Execute(op.InvalidateCmd{})
					}
					return material.Clickable(g, b, func(g G) D {
						if p.current != nil && item.id == p.current.Root {
							paint.FillShape(g.Ops, rgb(0x324752), clip.Rect{Max: image.Pt(g.Constraints.Max.X, g.Dp(48))}.Op())
						}
						g.Constraints.Min.Y = g.Dp(48)
						return layout.Inset{Left: 8, Right: 8}.Layout(g, func(g G) D {
							return layout.Flex{Alignment: layout.Middle}.Layout(g,
								layout.Rigid(func(g G) D { return iconAt(g, item.style.icon, 22) }),
								layout.Rigid(layout.Spacer{Width: 14}.Layout),
								layout.Flexed(1, func(g G) D {
									// Let Flex center the measured text within the full-height tap target.
									g.Constraints.Min.Y = 0
									label := material.Body1(p.th, item.label)
									if !g.Enabled() {
										label.Color = rgb(0x9aa5aa)
									}
									return label.Layout(g)
								}),
							)
						})
					})
				})
			}),
		)
	})
}
