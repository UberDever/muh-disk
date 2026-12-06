package disk

import (
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// A safe.directory value ending in /* would also trust every child.
func sharedWorktreePath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/storage/emulated/")
	profile, folder, found := strings.Cut(rest, "/")
	return ok && found && profile != "" && strings.Trim(profile, "0123456789") == "" &&
		folder != "" && filepath.Clean(path) == path && filepath.Base(path) != "*"
}

func rememberedWorktree(path string) bool {
	paths, err := Repos()
	return err == nil && slices.Contains(paths, path)
}

// Standalone Git and SSH do not inherit muh-disk's per-command exception.
// Change Termux's Git settings only at the user's explicit request.
func SetSharedGitTrust(dir string, enable bool) error {
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !sharedWorktreePath(path) || !rememberedWorktree(path) {
		return errors.New("select an enrolled Android shared-storage repository")
	}
	args := []string{"config", "--global", "--fixed-value"}
	if enable {
		args = append(args, "--replace-all", "safe.directory", path, path)
	} else {
		args = append(args, "--unset-all", "safe.directory", path)
	}
	_, err = gitCmd(path, nil, nil, args...)
	var exit *exec.ExitError
	if !enable && errors.As(err, &exit) && exit.ExitCode() == 5 {
		return nil
	}
	return err
}
