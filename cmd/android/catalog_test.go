package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestAttachFindsTheSavedPairing(t *testing.T) {
	dir, folder := t.TempDir(), filepath.Join(t.TempDir(), "photos")
	log := new(replica.Journal)
	var c mobileCatalog
	first, err := c.attach(dir, "", folder, log, replica.DefaultMIMERules)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := first.Invitation()
	if err := c.close(log); err != nil {
		t.Fatal(err)
	}
	// The folder picker can have an empty or stale list of registrations.
	r, err := c.attach(dir, "", folder, log)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close(log)
	if got, _ := r.Invitation(); want == "" || got != want || r.Root != first.Root {
		t.Fatal("opening the same saved folder created another pairing")
	}
	if entries, _, err := replica.ReadRegistrations(dir); err != nil || len(entries) != 1 {
		t.Fatal("the folder has a second private registration")
	}
}

func TestArchiveJobFollowsEarliestAttachedSchedule(t *testing.T) {
	dir := t.TempDir()
	at := time.Now().Add(time.Hour).Unix()
	for _, entry := range []struct {
		name string
		due  int64
		days int
	}{
		{"later", at + 100, 90},
		{"first", at, 90},
		{"detached", 0, 90},
		{"disabled", 0, 0},
	} {
		root := filepath.Join(dir, entry.name)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		cfg := replica.Config{Folder: "/photos", ArchiveFolder: "/history", ArchiveDays: entry.days, ArchiveNextRun: entry.due}
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "repo.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
		if entry.name == "detached" {
			if err := os.WriteFile(filepath.Join(root, "detached"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if next, err := nextArchiveTime(dir, nil); err != nil || next != at {
		t.Fatalf("want first attached schedule %d, got %d, %v", at, next, err)
	}
	if err := replica.ForgetRegistration(dir, filepath.Join(dir, "first")); err != nil {
		t.Fatal(err)
	}
	if next, err := nextArchiveTime(dir, nil); err != nil || next != at+100 {
		t.Fatalf("forgetting one repo lost another repo's job: %d, %v", next, err)
	}
}

func TestScheduledArchivesWithAndWithoutActivity(t *testing.T) {
	for _, mode := range []string{"cold", "running"} {
		t.Run(mode, func(t *testing.T) {
			data, volume := t.TempDir(), t.TempDir()
			dir := filepath.Join(data, "repositories")
			journal := new(replica.Journal)
			c := &mobileCatalog{journal: journal}
			r, err := c.attach(dir, "", filepath.Join(volume, "photos"), journal, replica.DefaultMIMERules)
			if err != nil {
				t.Fatal(err)
			}
			defer c.close(journal)
			if err := r.ConfigureArchive(filepath.Join(volume, "history"), 90); err != nil {
				t.Fatal(err)
			}
			if mode == "cold" {
				if err := c.close(journal); err != nil {
					t.Fatal(err)
				}
			}
			next := int64(-1)
			setJob := func(at int64) error { next = at; return nil }
			if err := c.scheduledArchives(t.Context(), data, setJob); err != nil {
				t.Fatal(err)
			}
			attached, _, err := replica.ReadRegistrations(dir)
			if err != nil {
				t.Fatal(err)
			}
			cfg := attached[r.Root]
			if cfg.ArchiveLastRun == 0 || next <= time.Now().Unix() || cfg.ArchiveNextRun != next {
				t.Fatalf("job did not run and schedule its successor: cfg=%+v next=%d", cfg, next)
			}
			if mode == "running" {
				if r.Config().ArchiveNextRun != next {
					t.Fatal("job opened a second copy of the running replica")
				}
				if err := c.detach(r); err != nil {
					t.Fatal(err)
				}
				if err := c.scheduledArchives(t.Context(), data, setJob); err != nil || next != -1 {
					t.Fatalf("detached replica retained a job: %d, %v", next, err)
				}
			} else {
				if len(c.live) != 0 {
					t.Fatal("cold job left a replica open")
				}
				history := new(replica.Journal)
				if err := history.StartDisk(filepath.Join(data, "logs")); err != nil {
					t.Fatal(err)
				}
				defer history.CloseDisk()
				if err := history.RestoreHistory(r.Root); err != nil || len(history.Events(r.Root, 1)) == 0 {
					t.Fatalf("cold job did not flush its log: %v", err)
				}
			}
		})
	}
}

func TestScheduledArchiveWaitsForMissingFolderAndHonorsStop(t *testing.T) {
	data, volume := t.TempDir(), t.TempDir()
	dir := filepath.Join(data, "repositories")
	folder := filepath.Join(volume, "photos")
	journal := new(replica.Journal)
	c := new(mobileCatalog)
	r, err := c.attach(dir, "", folder, journal, replica.DefaultMIMERules)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ConfigureArchive(filepath.Join(volume, "history"), 90); err != nil {
		t.Fatal(err)
	}
	if err := c.close(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(folder, folder+"-unmounted"); err != nil {
		t.Fatal(err)
	}
	next := int64(-1)
	setJob := func(at int64) error { next = at; return nil }
	before := time.Now().Unix()
	if err := c.scheduledArchives(t.Context(), data, setJob); err != nil || next <= before {
		t.Fatalf("unavailable folder should be retried later: %d, %v", next, err)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("job recreated missing shared folder: %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	next = -1
	if err := c.scheduledArchives(ctx, data, setJob); !errors.Is(err, context.Canceled) || next != -1 {
		t.Fatalf("stopped job scheduled new work: %d, %v", next, err)
	}
}
