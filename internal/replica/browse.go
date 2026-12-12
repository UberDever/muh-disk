package replica

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

const Checking = "Checking"

// BrowseContext pins an immutable Git revision and review maps. No checkout
// lock is held during listing or hashing. SelectFiles rechecks any action.
func (r *Repo) BrowseContext(ctx context.Context, dir string, show func([]WorkFile), update func([]WorkFile)) ([]WorkFile, error) {
	if dir != "" && !safePath(dir) {
		return nil, errors.New("invalid folder")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s := treeSnapshot{mimePolicy: r.mimePolicy}
	if v := r.choiceView.Load(); v != nil {
		s.choices = *v
	}
	if v := r.draftView.Load(); v != nil {
		s.drafts = *v
	}
	s.head, err = r.db.Ref("HEAD")
	if err != nil {
		return nil, err
	}
	if s.head != "" {
		s.entries, s.folders, err = r.db.DirectoryNames(ctx, s.head, dir)
		if err != nil {
			return nil, err
		}
	}
	items, err := s.directoryItems(root, dir)
	if err != nil {
		return nil, err
	}
	rows := make([]WorkFile, 0, len(items))
	for _, f := range items {
		if !f.Directory {
			f.State = Checking
		}
		rows = append(rows, f)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Directory != rows[j].Directory {
			return rows[i].Directory
		}
		return rows[i].Path < rows[j].Path
	})
	if show != nil {
		show(append([]WorkFile(nil), rows...))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.previous, err = r.baselineView()
	if err != nil {
		return nil, err
	}
	scan := reviewScan{ctx: ctx, repo: r, siblings: true, phase: "Browse", nextReport: time.Now().Add(5 * time.Second)}
	defer scan.closeParent()
	var buf []byte
	names := s.entries
	sent := 0
	next := time.Now().Add(100 * time.Millisecond)
	for start := 0; start < len(rows); start += 32 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+32, len(rows))
		var paths []string
		for _, f := range rows[start:end] {
			if _, ok := names[f.Path]; ok && !f.Directory {
				paths = append(paths, f.Path)
			}
		}
		s.entries = nil
		if len(paths) > 0 {
			s.entries, err = r.db.SelectedAt(s.head, paths)
			if err != nil {
				return nil, err
			}
		}
		for i := start; i < end; i++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			f := rows[i]
			p := f.Path
			if !f.Directory {
				var id string
				if c, ok := s.choices[p]; ok {
					id = c.Observed.Hash
				} else if _, tracked := s.entries[p]; tracked || s.drafts[p].Staged || strings.HasPrefix(s.previous[p], retiredPrefix) {
					if buf == nil {
						buf = make([]byte, chunkSize)
					}
					o, e := scan.observe(root, p, buf)
					if e != nil {
						return nil, e
					}
					id = o.Hash
				}
				f, err = s.reviewFile(p, id)
				if err != nil {
					return nil, err
				}
				scan.files++
			}
			if info, e := root.Lstat(p); e == nil && (info.IsDir() || info.Mode().IsRegular()) {
				f.Modified = info.ModTime()
			}
			rows[i] = f
			if update != nil && (i == 0 || time.Now().After(next)) {
				update(append([]WorkFile(nil), rows[sent:i+1]...))
				sent = i + 1
				next = time.Now().Add(100 * time.Millisecond)
			}
		}
	}
	return rows, nil
}

func (r *Repo) Browse(dir string) ([]WorkFile, error) { return r.BrowseContext(r.ctx, dir, nil, nil) }
