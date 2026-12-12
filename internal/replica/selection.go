package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type observation struct {
	Hash string
	Size int64
}

func observe(root *os.Root, path string) (observation, error) {
	file, err := openRegular(root, path)
	if os.IsNotExist(err) {
		return observation{}, nil
	}
	if err != nil {
		return observation{}, err
	}
	defer file.Close()
	hash, size, err := fileDigest(file)
	return observation{hash, size}, err
}

type choice struct {
	Action, Base, State string
	Observed            observation
	Draft               Draft
}

func sameDraft(a, b Draft) bool {
	return a.Submitted == b.Submitted && a.Base == b.Base && a.Staged == b.Staged && a.Remove == b.Remove && a.Erase == b.Erase && bytes.Equal(a.Data, b.Data)
}

func (s treeSnapshot) reviewFile(path, id string) (WorkFile, error) {
	state, err := s.state(path, id)
	f := WorkFile{Path: path, State: state, HasStage: s.drafts[path].Staged}
	if err != nil {
		return f, err
	}
	if _, tracked := s.entries[path]; tracked && state == Unstaged {
		f.State = "Changed"
	}
	if c, ok := s.choices[path]; ok {
		f.Pending = c.Action
		switch c.Action {
		case "Stage":
			if c.State == "Changed" {
				f.State = "Changed staged"
			} else {
				f.State = Staged
			}
		case "Remove":
			f.State = "Removal selected"
		case "Discard":
			f.State = "Discard selected"
		default:
			f.State = c.Action + " selected"
		}
	}
	return f, nil
}

func (f WorkFile) ReviewActions() []string {
	if f.Pending == "Remove" {
		return []string{"Restore", "Unstage"}
	}
	if f.Pending != "" {
		return []string{"Unstage"}
	}
	if f.HasStage {
		if f.State == Removed {
			return []string{"Restore"}
		}
		return []string{"Unstage"}
	}
	switch f.State {
	case Unstaged, PendingGC:
		return []string{"Stage"}
	case "Changed":
		return []string{"Stage", "Discard"}
	case Present, Waiting, Removed:
		return []string{"Remove"}
	}
	return nil
}

// SelectFiles records one batch in RAM. A later selection error leaves the batch unchanged.
func (r *Repo) SelectFiles(paths []string, action string) error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	next := maps.Clone(r.choices)
	if next == nil {
		next = map[string]choice{}
	}
	for _, p := range paths {
		if c, ok := next[p]; ok {
			if action != "Unstage" && !(action == "Restore" && c.Action == "Remove") {
				return fmt.Errorf("cancel the selection for %s first", p)
			}
			delete(next, p)
			continue
		}
		c, err := s.choose(root, p, action)
		if err != nil {
			return err
		}
		if action == "Stage" {
			if err := s.checkInlineSize(p, c.Observed.Size); err != nil {
				return err
			}
		}
		next[p] = c
	}
	r.setChoices(next)
	return nil
}

func (s treeSnapshot) choose(root *os.Root, p, action string) (choice, error) {
	o, err := observe(root, p)
	if err != nil {
		return choice{}, err
	}
	f, err := s.reviewFile(p, o.Hash)
	if err != nil {
		return choice{}, err
	}
	if !slices.Contains(f.ReviewActions(), action) || (action == "Stage" && o.Hash == "") {
		return choice{}, fmt.Errorf("%s unavailable for %s (%s)", action, p, f.State)
	}
	return choice{action, entryID(s.entries, p), f.State, o, s.drafts[p]}, nil
}

func (r *Repo) setChoices(next map[string]choice) {
	r.choices = next
	r.selectedCount.Store(int64(len(next)))
	r.revision.Add(1)
}
func (r *Repo) SelectionCount() int { return int(r.selectedCount.Load()) }
func (r *Repo) ClearSelection() error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.setChoices(nil)
	return nil
}

func (r *Repo) SelectAll() error {
	return r.SelectAllContext(r.ctx)
}

func (s *reviewScan) closeParent() {
	if s.parent != nil {
		s.parent.Close()
		s.parent = nil
	}
}

type reviewScan struct {
	parent     *os.File
	dir        string
	siblings   bool
	phase      string
	total      int
	ctx        context.Context
	repo       *Repo
	files      int
	bytes      int64
	nextReport time.Time
}

// Report during large files too. One buffer serves the entire scan.
func (s *reviewScan) check() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if now := time.Now(); !now.Before(s.nextReport) {
		count := fmt.Sprint(s.files)
		if s.total > 0 {
			count = fmt.Sprintf("%d/%d", s.files, s.total)
		}
		s.repo.event("result", fmt.Sprintf("%s · %s files · %.1f MiB read", s.phase, count, float64(s.bytes)/(1<<20)))
		s.nextReport = now.Add(5 * time.Second)
	}
	return nil
}

func (s *reviewScan) observe(root *os.Root, path string, buf []byte) (observation, error) {
	var file *os.File
	var err error
	if s.siblings {
		file, err = s.openSibling(root, path)
	} else {
		file, err = openRegular(root, path)
	}
	if os.IsNotExist(err) {
		return observation{}, nil
	}
	if err != nil {
		return observation{}, err
	}
	defer file.Close()
	h := sha256.New()
	size, err := io.CopyBuffer(h, reviewReader{file, s}, buf)
	return observation{hex.EncodeToString(h.Sum(nil)), size}, err
}

type reviewReader struct {
	file *os.File
	scan *reviewScan
}

func (r reviewReader) Read(buf []byte) (int, error) {
	if err := r.scan.check(); err != nil {
		return 0, err
	}
	n, err := r.file.Read(buf)
	r.scan.bytes += int64(n)
	return n, err
}

func (r *Repo) lockReview(ctx context.Context, action string) error {
	if r.treeMu.TryLock() {
		return nil
	}
	r.event("result", action+" · waiting for repository access")
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if r.treeMu.TryLock() {
				return nil
			}
		}
	}
}

func (m mimePolicy) checkInlineSize(p string, size int64) error {
	if size > noteLimit {
		if typ, blob := m.FileType(p); !blob {
			return fmt.Errorf("%s · %s · %d bytes exceeds the %d MiB inline limit", p, typ, size, noteLimit>>20)
		}
	}
	return nil
}

func (r *Repo) SelectAllContext(ctx context.Context) error {
	return r.selectAll(ctx, false)
}

// SelectEligibleContext lets the user review a partial selection before Submit.
// The noninteractive CLI requires the whole batch to fit.
func (r *Repo) SelectEligibleContext(ctx context.Context) error {
	return r.selectAll(ctx, true)
}

func (r *Repo) selectAll(ctx context.Context, allowSkipped bool) (err error) {
	skipped := 0
	start := time.Now()
	r.event("result", "Stage · scanning for changes")
	defer func() {
		if errors.Is(err, context.Canceled) {
			r.event("result", "Stage cancelled · previous selection kept")
		} else if err != nil {
			err = fmt.Errorf("Stage failed: %w", err)
		}
	}()
	if err := r.lockReview(ctx, "Stage"); err != nil {
		return err
	}
	defer r.treeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	s.choices = nil
	scan := reviewScan{siblings: true, phase: "Stage", ctx: ctx, repo: r, nextReport: start.Add(2 * time.Second)}
	defer scan.closeParent()
	buf := make([]byte, chunkSize)
	next := map[string]choice{}
	dirs := []string{""}
	for len(dirs) > 0 {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		if err := scan.check(); err != nil {
			return err
		}
		rows, err := s.directoryItems(root, dir)
		if err != nil {
			return err
		}
		for path, item := range rows {
			if item.Directory {
				dirs = append(dirs, path)
				continue
			}
			if s.drafts[path].Staged {
				continue
			}
			o, err := scan.observe(root, path, buf)
			if err != nil {
				return err
			}
			scan.files++
			f, err := s.reviewFile(path, o.Hash)
			if err != nil {
				return err
			}
			action := "Stage"
			switch f.State {
			case Removed:
				action = "Remove"
			case Unstaged, "Changed":
				if o.Hash == "" {
					return fmt.Errorf("%s disappeared during scan", path)
				}
			default:
				continue
			}
			if err := s.checkInlineSize(path, o.Size); err != nil {
				if !allowSkipped {
					return err
				}
				skipped++
				r.event("info", "Stage skipped · "+err.Error())
				continue
			}
			next[path] = choice{action, entryID(s.entries, path), f.State, o, s.drafts[path]}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.setChoices(next)
	if skipped > 0 {
		r.event("warning", fmt.Sprintf("Stage · %d skipped above %d MiB inline limit · see Full log", skipped, noteLimit>>20))
	}
	r.event("result", fmt.Sprintf("Stage complete · %d selected · %d files checked · %s", len(next), scan.files, time.Since(start).Round(time.Millisecond)))
	return nil
}

// Validate every observation, including Git entries, before changing files or review.json.
func (r *Repo) SubmitSelection() error {
	return r.SubmitSelectionContext(r.ctx, nil)
}

// applying marks the point after which cancellation could leave a partial edit.
func (r *Repo) SubmitSelectionContext(ctx context.Context, applying func()) (err error) {
	start := time.Now()
	r.event("result", fmt.Sprintf("Submit · checking %d selections", r.SelectionCount()))
	defer func() {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			r.event("result", "Submit cancelled · selection kept")
		} else if err != nil {
			err = fmt.Errorf("Submit failed: %w", err)
		}
	}()
	if err := r.lockReview(ctx, "Submit"); err != nil {
		return err
	}
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	paths := slices.Sorted(maps.Keys(r.choices))
	if len(paths) == 0 {
		r.event("result", "Submit · no selections")
		return nil
	}
	scan := reviewScan{ctx: ctx, repo: r, phase: "Submit · checking", total: len(paths), nextReport: start.Add(2 * time.Second)}
	defer scan.closeParent()
	buf := make([]byte, chunkSize)
	// For a pure Stage batch, capture verifies the selected hash while
	// reading the bytes. Mixed edits still require the full preflight.
	stageOnly := !slices.ContainsFunc(paths, func(p string) bool { return r.choices[p].Action != "Stage" })
	scan.siblings = stageOnly
	next := map[string]Draft{}
	replacements := map[string]*preparedEntry{}
	for i, p := range paths {
		scan.files = i
		if err := scan.check(); err != nil {
			return err
		}
		c := r.choices[p]
		if !stageOnly {
			if err := c.validateFile(root, p, &scan, buf); err != nil {
				return err
			}
		}
		if entryID(s.entries, p) != c.Base || !sameDraft(s.drafts[p], c.Draft) {
			return fmt.Errorf("%s: Git entry changed since selection", p)
		}
	}
	scan.phase = "Submit · preparing"
	for i, p := range paths {
		scan.files = i
		if err := scan.check(); err != nil {
			return err
		}
		c := r.choices[p]
		o := c.Observed
		switch c.Action {
		case "Stage":
			b, err := r.captureReview(root, p, &scan, o.Hash)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			hash, err := r.contentID(p, b)
			if err != nil {
				return err
			}
			if hash != o.Hash {
				return fmt.Errorf("%s changed since selection", p)
			}
			next[p] = Draft{Data: b, Submitted: true, Staged: true, Base: c.Base}
		case "Remove":
			next[p] = Draft{Remove: true, Staged: true, Base: c.Base, Erase: o.Hash}
		case "Unstage":
		case "Restore", "Discard":
			if c.Action == "Restore" && o.Hash != "" {
				continue
			}
			var peers []Peer
			if c.Action == "Discard" {
				peers = r.Config().Peers
			}
			entry, err := r.prepareEntry(ctx, root, p, s.entries[p], peers)
			if err != nil {
				if c.Action == "Restore" && errors.Is(err, errMissingBlock) {
					continue
				}
				return fmt.Errorf("%s: %w", p, err)
			}
			defer entry.tmp.close()
			replacements[p] = entry
		default:
			return fmt.Errorf("unsupported action %q", c.Action)
		}
	}
	// A file read early can disappear while we capture a later file.
	// Resolve parents again and check presence without reading the data twice.
	if stageOnly {
		scan.closeParent()
		scan.phase = "Submit · checking presence"
		for i, p := range paths {
			scan.files = i
			if err := scan.check(); err != nil {
				return err
			}
			if err := scan.checkSibling(root, p, r.choices[p].Observed.Size); err != nil {
				return fmt.Errorf("%s missing or changed during Submit: %w", p, err)
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	if head != s.head {
		return errors.New("HEAD changed during Submit")
	}
	scan.phase = "Submit · rechecking"
	for i, p := range paths {
		scan.files = i
		if err := scan.check(); err != nil {
			return err
		}
		c := r.choices[p]
		if !sameDraft(r.drafts[p], c.Draft) {
			return fmt.Errorf("%s: submitted entry changed", p)
		}
		if len(replacements) > 0 {
			if err := c.validateFile(root, p, &scan, buf); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if applying != nil {
		applying()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.event("result", fmt.Sprintf("Submit · applying %d selections", len(paths)))
	for _, p := range paths {
		c := r.choices[p]
		if entry := replacements[p]; entry != nil {
			if err := entry.install(r, root, p, c.Observed.Hash); err != nil {
				return err
			}
		} else if c.Action == "Restore" && c.Observed.Hash == "" {
			if err := r.invalidateCheckoutLocked(head); err != nil {
				return err
			}
			delete(s.previous, p)
			if err := writeJSON(filepath.Join(r.Root, "checkout.json"), s.previous); err != nil {
				return err
			}
		}
	}
	if err := r.updateDrafts(func(m map[string]Draft) error {
		for _, p := range paths {
			delete(m, p)
		}
		maps.Copy(m, next)
		return nil
	}); err != nil {
		return err
	}
	r.setChoices(nil)
	for _, p := range paths {
		if next[p].Remove {
			if j := r.jobs[p]; j != nil {
				if j.cancel != nil {
					j.cancel()
				}
				delete(r.jobs, p)
			}
		}
	}
	if err := r.finishPendingRemovals(root, s.entries); err != nil {
		return err
	}
	r.requestCheckout()
	r.event("result", fmt.Sprintf("Submitted %d file choices · %s", len(paths), time.Since(start).Round(time.Millisecond)))
	return nil
}
func (o observation) String() string {
	if o.Hash == "" {
		return "absent"
	}
	return fmt.Sprintf("%d bytes, SHA-256 %s", o.Size, o.Hash)
}

func (c choice) validateFile(root *os.Root, p string, scan *reviewScan, buf []byte) error {
	o, err := scan.observe(root, p, buf)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	if o != c.Observed {
		return fmt.Errorf("%s changed since selection (was %s, now %s)", p, c.Observed, o)
	}
	return nil
}
