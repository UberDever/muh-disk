package main

import (
	"context"
	"errors"
	"testing"

	"gioui.org/app"
)

func TestCommandFeedbackFollowsItsView(t *testing.T) {
	a, b := &session{ctx: context.Background()}, &session{ctx: context.Background()}
	p := &panel{window: new(app.Window), current: a, results: make(chan outcome, 1)}
	p.goTo("peers")
	result := p.foregroundResult()
	result(outcome{session: a, text: "Peer saved"})
	p.accept(<-p.results)
	if p.message != "Peer saved" || p.failed {
		t.Fatalf("same view lost its result: %q, failed %t", p.message, p.failed)
	}

	result = p.foregroundResult()
	p.goTo("settings")
	if p.message != "" || p.failed {
		t.Fatalf("previous message remained visible: %q", p.message)
	}
	p.goTo("peers")
	p.message = "Current view"
	result(outcome{session: a, err: errors.New("old probe failed"), foundPeer: "old fingerprint", probeText: "old IP"})
	p.accept(<-p.results)
	if p.message != "Current view" || p.failed || p.foundPeer != "" {
		t.Fatalf("late result overwrote current view: %q, failed %t, peer %q", p.message, p.failed, p.foundPeer)
	}

	result = p.foregroundResult()
	p.current = b
	p.goTo("peers")
	result(outcome{session: a, text: "Previous repository"})
	p.accept(<-p.results)
	if p.message != "" || p.failed {
		t.Fatalf("message crossed repositories: %q", p.message)
	}

	// Review navigates to the repository before starting the commit.
	p.goTo("review")
	p.goTo("repo")
	result = p.foregroundResult()
	result(outcome{session: b, text: "Committed"})
	p.accept(<-p.results)
	if p.message != "Committed" {
		t.Fatalf("destination lost the commit result: %q", p.message)
	}

	result = p.foregroundResult()
	result(outcome{session: b, err: errors.New("sync failed")})
	p.accept(<-p.results)
	if p.message != "sync failed" || !p.failed {
		t.Fatalf("current error not shown: %q, failed %t", p.message, p.failed)
	}
	p.goTo("blobs")
	if p.message != "" || p.failed {
		t.Fatalf("old error followed navigation: %q, failed %t", p.message, p.failed)
	}
}
