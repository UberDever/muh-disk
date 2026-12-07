package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type repoIdentity struct {
	root, key os.FileInfo
	keyPath   string
}

func captureIdentity(root, statePath string) (repoIdentity, error) {
	dir, err := os.Lstat(root)
	if err != nil {
		return repoIdentity{}, err
	}
	keyPath := filepath.Join(filepath.Dir(statePath), "identity.key")
	key, err := os.Lstat(keyPath)
	if err != nil {
		return repoIdentity{}, err
	}
	if !dir.IsDir() || !key.Mode().IsRegular() {
		return repoIdentity{}, errors.New("invalid worktree directory or repository identity file")
	}
	return repoIdentity{root: dir, key: key, keyPath: keyPath}, nil
}

// CheckIdentity checks that the enrolled path still names this open repository.
// In particular, a copy can have the same peer key but be a different worktree.
func (e *Engine) CheckIdentity() error {
	currentRoot, err := os.Lstat(e.root)
	if err == nil && os.SameFile(currentRoot, e.identity.root) {
		var currentKey os.FileInfo
		currentKey, err = os.Lstat(e.identity.keyPath)
		if err == nil && os.SameFile(currentKey, e.identity.key) &&
			currentKey.Size() == e.identity.key.Size() && currentKey.ModTime().Equal(e.identity.key.ModTime()) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("repository unavailable at %s: %w", e.root, err)
	}
	return fmt.Errorf("repository at %s was replaced; reopen it", e.root)
}
