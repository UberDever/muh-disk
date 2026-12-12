//go:build android

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) openArchive(r *replica.Repo) {
	cfg := r.Config()
	folder, days := cfg.ArchiveFolder, cfg.ArchiveDays
	if folder == "" {
		folder = r.Folder + "-history"
		days = replica.DefaultArchiveDays
	}
	p.archiveFolder.SetText(folder)
	p.archiveDays.SetText(strconv.Itoa(days))
	p.goTo("Archive (TTL)")
}

func (p *panel) archiveRows(r *replica.Repo) {
	cfg := r.Config()
	if cfg.ArchiveFolder == "" {
		p.label("Automatic archive is off.")
	} else {
		p.label(fmt.Sprintf("Archive blobs after %d days on this device.", cfg.ArchiveDays))
		if cfg.ArchiveNextRun > 0 {
			p.label("Next run due " + time.Unix(cfg.ArchiveNextRun, 0).Local().Format("2 Jan 2006, 15:04"))
		}
	}
	p.label("Archive folder")
	p.input(&p.archiveFolder, r.Folder+"-history")
	p.label("Days to keep each blob on this device")
	p.input(&p.archiveDays, strconv.Itoa(replica.DefaultArchiveDays))
	p.primary("save-archive", "Save schedule", saveVisual, func() {
		folder := strings.TrimSpace(p.archiveFolder.Text())
		days, err := strconv.Atoi(strings.TrimSpace(p.archiveDays.Text()))
		if err != nil || days < 1 {
			p.log("error", "Enter at least one day")
			return
		}
		if folder == "" {
			p.log("error", "Choose an archive folder")
			return
		}
		if !filepath.IsAbs(folder) {
			folder = filepath.Join(p.volume, folder)
		}
		folder = filepath.Clean(folder)
		for _, other := range p.repos {
			if replica.FoldersOverlap(folder, other.Folder) {
				p.log("error", "Choose an archive folder outside "+other.Folder)
				return
			}
		}
		for _, other := range p.detached {
			if replica.FoldersOverlap(folder, other.Folder) {
				p.log("error", "Choose an archive folder outside "+other.Folder)
				return
			}
		}
		p.archiveFolder.SetText(folder)
		p.action(func() error {
			if err := r.ConfigureArchive(folder, days); err != nil {
				return err
			}
			return updateArchiveJob()
		})
	})
	if cfg.ArchiveFolder == "" {
		return
	}
	if strings.TrimSpace(p.archiveFolder.Text()) == cfg.ArchiveFolder && strings.TrimSpace(p.archiveDays.Text()) == strconv.Itoa(cfg.ArchiveDays) {
		p.primary("run-archive", "Run saved schedule now", archiveVisual, func() {
			p.action(func() error { return errors.Join(r.RunArchive(), updateArchiveJob()) })
		})
	}
	p.addButton("disable-archive", "Disable schedule", func() {
		p.action(func() error {
			if err := r.ConfigureArchive("", 0); err != nil {
				return err
			}
			return updateArchiveJob()
		})
	})
}
