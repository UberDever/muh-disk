package replica

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// An inactive registration can be detached or have a temporarily unavailable folder.
type InactiveRegistrations map[string]Config

// ReadRegistrations reads only private device settings. An attached folder
// can be temporarily unavailable, for example before shared storage mounts.
func ReadRegistrations(dir string) (map[string]Config, InactiveRegistrations, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	dirs, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	attached := make(map[string]Config)
	inactive := make(InactiveRegistrations)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		root := filepath.Join(dir, d.Name())
		var cfg Config
		if err := readJSON(filepath.Join(root, "repo.json"), &cfg); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "detached")); !os.IsNotExist(err) || cfg.Folder == "" {
			inactive[root] = cfg
			continue
		}
		attached[root] = cfg
	}
	return attached, inactive, nil
}

func OpenRegistered(dir string, log *Journal) (map[string]*Repo, InactiveRegistrations, error) {
	attached, inactive, err := ReadRegistrations(dir)
	if err != nil {
		return nil, nil, err
	}
	active := make(map[string]*Repo)
	for _, root := range slices.Sorted(maps.Keys(attached)) {
		cfg := attached[root]
		r, err := Open(root, cfg.Name, log)
		if err != nil {
			log.Add(root, "error", err.Error())
			inactive[root] = cfg
			continue
		}
		active[root] = r
	}
	return active, inactive, nil
}

// ForFolder reuses a registration only for its own folder. A legacy replica
// with private files can take its first shared folder through the picker.
func (entries InactiveRegistrations) ForFolder(selected, folder string) (string, error) {
	if cfg, ok := entries[selected]; !ok || (cfg.Folder != "" && cfg.Folder != folder) {
		selected = ""
	}
	for root, cfg := range entries {
		if cfg.Folder != folder {
			continue
		}
		if selected != "" && selected != root {
			return "", errors.New("this folder already has a replica")
		}
		selected = root
	}
	return selected, nil
}

// ForgetRegistration unlinks only the private catalog entry. Some older
// registrations can still have their only copy of a payload in private storage.
func ForgetRegistration(catalog, registration string) error {
	name, err := filepath.Rel(catalog, registration)
	if err != nil || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return errors.New("invalid repository registration")
	}
	dir, err := os.OpenRoot(catalog)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Lstat(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid repository registration")
	}
	err = dir.Remove(filepath.Join(name, "repo.json"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
