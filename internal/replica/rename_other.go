//go:build !linux

package replica

import "os"

func renameExclusive(dir *os.Root, from, to string) error { return linkAndRemove(dir, from, to) }
