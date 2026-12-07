package main

import (
	"slices"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

type eventKind string

const (
	logDetail  eventKind = "Detail"
	logInfo    eventKind = "Info"
	logOK      eventKind = "Done"
	logWait    eventKind = "Waiting"
	logError   eventKind = "Error"
	eventLimit           = 200
)

type activityEvent struct {
	at         time.Time
	kind       eventKind
	root, text string
}

type eventHistory struct {
	mu        sync.Mutex
	entries   []activityEvent
	full      []activityEvent
	fullStart int
}

func (h *eventHistory) add(root string, kind eventKind, text string) {
	if text == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e := activityEvent{time.Now(), kind, root, text}
	const fullLimit = 2000
	if len(h.full) < fullLimit {
		h.full = append(h.full, e)
	} else {
		h.full[h.fullStart] = e
		h.fullStart = (h.fullStart + 1) % fullLimit
	}
	if kind == logDetail {
		return
	}
	if len(h.entries) == eventLimit {
		h.entries = slices.Delete(h.entries, 0, 1)
	}
	h.entries = append(h.entries, e)
}

func (h *eventHistory) list(root string) []activityEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	var entries []activityEvent
	for _, e := range h.entries {
		if root == "" || root == e.root {
			entries = append(entries, e)
		}
	}
	return entries
}

func (h *eventHistory) details(root string) []activityEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	var entries []activityEvent
	for i := range h.full {
		e := h.full[(h.fullStart+i)%len(h.full)]
		if root == "" || root == e.root {
			entries = append(entries, e)
		}
	}
	return entries
}

// Record job and schedule transitions once per worker pass, including passes
// completed while another repository is on screen.
func (s *session) logPass() func() {
	if s.events == nil {
		return func() {}
	}
	before := make(map[string]engine.Job)
	for _, j := range s.repo.TransferJobs() {
		before[j.Path] = j
	}
	scheduled := s.repo.ScheduleStatus()
	return func() {
		for _, j := range s.repo.TransferJobs() {
			old := before[j.Path]
			if old.CID == j.CID && old.State == j.State && old.Error == j.Error {
				continue
			}
			kind := logInfo
			switch j.State {
			case "received":
				kind = logOK
			case "waiting":
				kind = logWait
			}
			msg := j.Path + " · " + j.State
			if j.Error != "" {
				msg += "\n" + j.Error
			}
			s.events.add(s.root, kind, msg)
		}
		next := s.repo.ScheduleStatus()
		if next.At != "" && next != scheduled {
			kind := logInfo
			switch next.State {
			case "Completed":
				kind = logOK
			case "Waiting":
				kind = logWait
			}
			s.events.add(s.root, kind, next.String())
		}
	}
}
