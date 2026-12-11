//go:build !unix

package replica

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
)

func openWorkDir(root *os.Root, dir string) (*os.File, error) {
	if !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") {
		return nil, &os.PathError{Op: "open", Path: dir, Err: fs.ErrInvalid}
	}
	for d := dir; d != "."; d = path.Dir(d) {
		info, err := root.Lstat(d)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, &os.PathError{Op: "open", Path: d, Err: errFileType}
		}
	}
	return root.Open(dir)
}

func rmdirWorkFolder(root *os.Root, dir string) error {
	// Shared folders are supported on Android and the Unix test host. A
	// generic os.Root.Remove could unlink a concurrent replacement file.
	return &os.PathError{Op: "rmdir", Path: dir, Err: errors.ErrUnsupported}
}
