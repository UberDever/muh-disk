//go:build !linux

package replica

import "os"

func sameFileChangeTime(a, b os.FileInfo) bool { return true }

func fileChangeTime(os.FileInfo) int64           { return 0 }
func fileIdentityChange(a, b os.FileInfo) string { return "file identity changed" }
