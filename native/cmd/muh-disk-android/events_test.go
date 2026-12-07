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
