package replica

import (
	"fmt"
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

func fileChangeTime(st os.FileInfo) int64 {
	return st.Sys().(*syscall.Stat_t).Ctim.Nano()
}

func fileIdentityChange(a, b os.FileInfo) string {
	x, y := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("device/inode %d/%d → %d/%d", x.Dev, x.Ino, y.Dev, y.Ino)
}
