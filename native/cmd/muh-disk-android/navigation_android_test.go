package main

import (
	"context"
	"errors"
	"testing"

	"gioui.org/app"
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/engine"
)

func TestLateResultKeepsItsLogScope(t *testing.T) {
	p := &panel{runtime: &repoRuntime{}, window: new(app.Window), results: make(chan outcome, 1)}
	p.goTo("peers")
	result := p.foregroundResult("/one")
	p.goTo("settings")
	result(outcome{err: errors.New("old probe failed"), foundPeer: "old fingerprint"})
	p.accept(<-p.results)
	events := p.runtime.events.list("")
	if p.foundPeer != "" || len(events) != 1 || events[0].root != "/one" || events[0].kind != logError || events[0].at.IsZero() || len(p.runtime.events.list("/two")) != 0 {
		t.Fatal(events, p.foundPeer)
	}
}
func TestDashboardAndScopedLinks(t *testing.T) {
	a := &session{ctx: context.Background(), root: "/first/photos"}
	b := &session{ctx: context.Background(), root: "/second/photos"}
	p := &panel{window: new(app.Window), page: "home", viewGeneration: 1}
	p.accept(outcome{view: 1, opened: true, keepPage: true, session: a, status: engine.Status{Root: a.root}})
	if p.page != "home" || p.current != a {
		t.Fatal("restore left dashboard")
	}
	for _, route := range []struct{ from, to string }{
		{"home", "settings"}, {"home", "repo"}, {"settings", "mime"}, {"settings", "schedule"}, {"repo", "whoami"}, {"repo", "blobs"}, {"repo", "jobs"}, {"repo", "stage"},
	} {
		p.goTo(route.from)
		p.selectPage(p.state.Root, route.to)
		if p.page != route.to || p.backPage() != route.from {
			t.Fatalf("route %v opened %s with parent %s", route, p.page, p.backPage())
		}
	}
	p.goTo("home")
	p.accept(outcome{view: p.viewGeneration, opened: true, session: b, status: engine.Status{Root: b.root}, destination: "settings", parent: "home"})
	if p.state.Root != b.root || p.page != "settings" || p.backPage() != "home" {
		t.Fatal("gear opened wrong repository")
	}
}

func TestReceiveFilesKeepsOnlySelectedRepoAndFilter(t *testing.T) {
	a := &session{ctx: context.Background(), root: "/a"}
	b := &session{ctx: context.Background(), root: "/b"}
	p := &panel{runtime: &repoRuntime{}, page: "repo", current: a, window: new(app.Window), hold: true}
	p.goTo("blobs")
	if p.blobTag != "pending" || p.blobsLoaded {
		t.Fatal("wanted a fresh pending view")
	}
	result := outcome{session: a, view: p.viewGeneration, passive: true, blobTag: "pending", blobs: []catalog.Blob{{Path: "missing.jpg"}}}
	p.accept(result)
	if !p.blobsLoaded || len(p.listedBlobs) != 1 {
		t.Fatal("did not show pending result")
	}
	p.selectBlobTag("all")
	result.err = errors.New("old filter")
	p.accept(result)
	if p.blobsLoaded || p.refreshError != "" {
		t.Fatal("old result replaced the all filter")
	}
	result.blobTag = "all"
	result.err = errors.New("list failed")
	p.accept(result)
	p.accept(result)
	if events := p.runtime.events.list(a.root); len(events) != 1 || events[0].text != "list failed" {
		t.Fatalf("refresh errors in bottom log: %+v", events)
	}
	result.err = nil
	p.accept(result)
	if !p.blobsLoaded {
		t.Fatal("all filter was not loaded")
	}
	p.current = b
	p.goTo("blobs")
	p.accept(result)
	if p.blobTag != "pending" || p.blobsLoaded || len(p.listedBlobs) > 0 {
		t.Fatal("carried repo A into repo B")
	}
}

func TestLocalRemovalReviewPreservesOtherChoices(t *testing.T) {
	p := &panel{current: &session{}, page: "review", window: new(app.Window), theme: material.NewTheme(), buttons: make(map[string]*widget.Clickable)}
	p.applyReview(outcome{changes: []string{"missing\ta", "restored\tb", "added\tc", "restored\td"}})
	p.review(layout.Context{})
	bulk := func(id string, want bool) {
		t.Helper()
		p.buttons[id].Click()
		p.rows = nil
		p.review(layout.Context{}) // Process the action without laying out any file row.
		for _, d := range p.choices {
			if d.selected.Value != want {
				t.Fatalf("%s left %s selected=%t", id, d.path, d.selected.Value)
			}
		}
	}
	p.choices[1].selected.Value = true
	bulk("review-select-all", true)
	p.choices[0].selected.Value = false
	bulk("review-clear-all", false)
	p.busy = "Refreshing review"
	bulk("review-select-all", false)
	p.busy = ""
	bulk("review-select-all", true)
	p.removeArmed = "c"
	p.preparedRemoval = &catalog.LocalRemoval{}
	p.applyReview(outcome{changes: []string{"missing\ta", "restored\tb", "missing\td"}})
	if p.removeArmed != "" || p.preparedRemoval != nil || !p.reviewed {
		t.Fatal("reused old removal confirmation")
	}
	for _, d := range p.choices {
		if d.selected.Value != (d.path == "a" || d.path == "b") {
			t.Fatalf("unexpected selection %s %s", d.flag, d.path)
		}
	}
	p.removeArmed = "c"
	p.preparedRemoval = &catalog.LocalRemoval{}
	p.goTo("repo")
	if p.preparedRemoval != nil || p.removeArmed != "" || p.reviewed {
		t.Fatal("removal survived leaving review")
	}
}

func TestScopedRepositoryActions(t *testing.T) {
	p := &panel{current: &session{}, theme: material.NewTheme(), buttons: make(map[string]*widget.Clickable)}
	p.blobs(layout.Context{})
	if p.buttons["receive-bulk"] == nil || p.buttons["nav-jobs"] != nil {
		t.Fatal("unexpected actions on Receive files")
	}
	p.settings(layout.Context{})
	if p.buttons["close"] != nil || p.buttons["detach"] == nil {
		t.Fatal("unexpected repository settings actions")
	}
	p.overview(layout.Context{})
	if p.buttons["nav-jobs"] == nil {
		t.Fatal("repository jobs disappeared from the repository")
	}
}

func TestPeerDetailsAndFilteredStageSelection(t *testing.T) {
	s := &session{root: "/repo"}
	p := &panel{current: s, runtime: &repoRuntime{}, theme: material.NewTheme(), window: new(app.Window), buttons: map[string]*widget.Clickable{}}
	peer := content.Peer{Name: "Phone", Address: "192.168.0.125:4771", ID: "phone-id"}
	p.state.Peers = []content.Peer{peer}
	p.goTo("peers")
	p.peers(layout.Context{})
	if p.peerDetails != "" || !p.refreshPeerNames {
		t.Fatal("wanted names refresh and collapsed addresses")
	}
	p.buttons["details-"+peer.ID].Click()
	p.peers(layout.Context{})
	if p.peerDetails != peer.ID {
		t.Fatal("did not open peer details")
	}
	a := engine.LocalFile{Blob: catalog.Blob{Path: "photos/one.jpg"}}
	b := engine.LocalFile{Blob: catalog.Blob{Path: "two.jpg"}}
	p.state.LocalFiles = []engine.LocalFile{a, b}
	p.goTo("stage")
	p.stageFilter.SetText("PHOTO")
	p.stages(layout.Context{})
	p.buttons["stage-select-all"].Click()
	p.stages(layout.Context{})
	if !p.stageChecks[a].Value || p.stageChecks[b] != nil {
		t.Fatal("select all escaped filter")
	}
	p.buttons["stage-clear-all"].Click()
	p.stages(layout.Context{})
	if p.stageChecks[a].Value {
		t.Fatal("clear all left a selected stage")
	}
}
