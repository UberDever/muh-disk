package main

import (
	"fmt"
	"testing"
)

func TestEventHistoryRemainsBoundedAndScoped(t *testing.T) {
	var h eventHistory
	for i := 0; i < eventLimit+1; i++ {
		h.add("/a/photos", logInfo, fmt.Sprint(i))
	}
	h.add("/b/photos", logError, "could not open")
	h.add("", logOK, "daemon started")
	all := h.list("")
	if len(all) != eventLimit || all[0].text != "3" || all[len(all)-1].at.IsZero() {
		t.Fatal("incorrect retained log")
	}
	other := h.list("/b/photos")
	if len(other) != 1 || other[0].kind != logError || other[0].text != "could not open" {
		t.Fatal(other)
	}
}

func TestFullLogRetainsFileDetailSeparately(t *testing.T) {
	var h eventHistory
	h.add("/one", logInfo, "staging")
	for i := 0; i < 2001; i++ {
		h.add("/one", logDetail, fmt.Sprint(i))
	}
	h.add("/two", logOK, "published")
	full := h.details("/one")
	if len(full) != 1999 || full[0].text != "2" || full[len(full)-1].text != "2000" {
		t.Fatal("detailed history lost order or scope")
	}
	brief := h.list("/one")
	if len(brief) != 1 || brief[0].text != "staging" {
		t.Fatal(brief)
	}
}
