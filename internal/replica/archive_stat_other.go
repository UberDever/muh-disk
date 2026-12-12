//go:build !linux

package replica

import "os"

func sameFileChangeTime(a, b os.FileInfo) bool { return true }
