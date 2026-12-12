//go:build !android

package replica

import "os"

func publishSharedFile(dir *os.Root, from, to string) error {
	return renameExclusive(dir, from, to)
}
