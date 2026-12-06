//go:build !linux

package disk

import "os"

func installDelivery(dir *os.Root, staged, dest string) error { return dir.Link(staged, dest) }
