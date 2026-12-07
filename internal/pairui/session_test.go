package pairui

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func TestSession(t *testing.T) {
	s, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	type result struct {
		value string
		err   error
	}
	ask := func(p Request) chan result {
		done := make(chan result, 1)
		go func() { v, e := Ask(s.Ticket(), p); done <- result{v, e} }()
		return done
	}
	for _, p := range []Request{{Kind: "confirm", Text: "Fingerprint"}, {Kind: "secret", Text: "Passphrase"}, {Kind: "choice", Choices: []string{"/a", "/b"}}} {
		done := ask(p)
		raw, err := s.Next()
		if err != nil {
			t.Fatal(err)
		}
		var received Request
		if json.Unmarshal([]byte(raw), &received) != nil || received.Kind != p.Kind {
			t.Fatal(raw)
		}
		if err := s.Answer("fixture"); err != nil {
			t.Fatal(err)
		}
		if got := <-done; got.err != nil || got.value != "fixture" {
			t.Fatal(got)
		}
	}
	c := s.config
	c.Token = "wrong"
	raw, _ := json.Marshal(c)
	if _, err := Ask(base64.RawURLEncoding.EncodeToString(raw), Request{Kind: "active"}); err == nil {
		t.Fatal("invalid capability accepted")
	}
	done := ask(Request{Kind: "secret", Text: "Password"})
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	select {
	case got := <-done:
		if got.err == nil {
			t.Fatal("cancel accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel hung")
	}
}
