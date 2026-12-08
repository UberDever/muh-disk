package main

import (
	"context"
	"errors"
	"fmt"

	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/native/engine"
)

func (p *panel) stages(g layout.Context) {
	if len(p.stageReview) > 0 {
		p.heading("Remove " + counted(len(p.stageReview), "stage") + "?")
		for _, f := range p.stageReview {
			p.note(f.Path)
		}
		label := "Remove these staged copies"
		if p.forceStageRemoval {
			p.note("A selected stage may be the only delivery copy. Discarding it can permanently lose those bytes.")
			label = "Discard anyway"
		}
		p.button(g, "stage-confirm", label, true, p.busy == "", p.removeSelectedStages)
		p.button(g, "stage-cancel", "Keep copies", false, p.busy == "", func() { p.stageReview = nil; p.forceStageRemoval = false })
		return
	}
	p.field("Filter by filename", "Filename or folder", &p.stageFilter)
	p.disclosure(g, "stage-history", "Show released and removed stages", "Show retained stages only", &p.stageHistory)
	rows := engine.FilterStages(p.state.LocalFiles, p.stageHistory, p.stageFilter.Text())
	if len(rows) == 0 {
		p.note("No matching stages.")
		return
	}
	if p.stageChecks == nil {
		p.stageChecks = make(map[engine.LocalFile]*widget.Bool)
	}
	var visible []*widget.Bool
	var selected []engine.LocalFile
	for _, f := range rows {
		if !f.Retained() {
			continue
		}
		box := p.stageChecks[f]
		if box == nil {
			box = new(widget.Bool)
			p.stageChecks[f] = box
		}
		visible = append(visible, box)
		if box.Value {
			selected = append(selected, f)
		}
	}
	if len(visible) > 0 {
		p.selectionButtons(g, "stage", func(value bool) {
			for _, box := range visible {
				box.Value = value
			}
		})
		p.button(g, "stage-remove", fmt.Sprintf("Remove selected (%d)…", len(selected)), false, p.busy == "" && len(selected) > 0, func() { p.stageReview = selected })
	}
	for i, f := range rows {
		name := f.Path
		if (i > 0 && rows[i-1].Path == f.Path) || (i+1 < len(rows) && rows[i+1].Path == f.Path) {
			name += " · " + f.CID
		}
		if !f.Retained() {
			p.note(f.StageStatus() + " · " + name)
			continue
		}
		check := material.CheckBox(p.theme, p.stageChecks[f], name+" · "+formatSize(f.Size))
		p.rows = append(p.rows, check.Layout)
	}
}

func (p *panel) removeSelectedStages() {
	s := p.current
	if s == nil || p.busy != "" || !s.addWorker() {
		return
	}
	items := p.stageReview
	force := p.forceStageRemoval
	p.forceStageRemoval = false
	p.stageReview, p.stageChecks = nil, nil
	ctx, cancel := context.WithCancel(s.ctx)
	p.interrupt, p.busy = cancel, "Removing staged copies…"
	deliver := p.foregroundResult(s.root)
	go func() {
		defer s.workersDone.Done()
		defer cancel()
		msg, err := s.repo.RemoveStages(ctx, items, force)
		status, snapErr := s.repo.Snapshot()
		r := outcome{session: s, status: status, refreshed: snapErr == nil, text: msg, err: errors.Join(err, snapErr)}
		if errors.Is(err, engine.ErrOnlyStage) {
			r.stageLoss = items
		}
		deliver(r)
	}()
}
