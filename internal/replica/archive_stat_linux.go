package replica

import (
	"os"
	"syscall"
)

// An editor can restore mtime after writing different bytes. Linux and
// Android also expose the kernel-maintained change time for this final check.
func sameFileChangeTime(a, b os.FileInfo) bool {
	before := a.Sys().(*syscall.Stat_t)
	after := b.Sys().(*syscall.Stat_t)
	return before.Ctim == after.Ctim
}
