package main

import (
	"context"
	"errors"
	"testing"

	"gioui.org/app"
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
		{"home", "settings"}, {"home", "repo"}, {"settings", "mime"}, {"settings", "schedule"}, {"repo", "whoami"}, {"repo", "blobs"}, {"repo", "jobs"},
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
