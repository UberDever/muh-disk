package disk

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

func recordName(path string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(path))) }
func (r *Repo) baseline(path string) (Payload, error) {
	raw, err := os.ReadFile(filepath.Join(r.State, "baseline", recordName(path)))
	if err != nil {
		return Payload{}, err
	}
	s, err := decode(raw)
	if err != nil || len(s) != 3 || s[0] != path {
		return Payload{}, fmt.Errorf("invalid local baseline for %q", path)
	}
	size, err := strconv.ParseInt(s[2], 10, 64)
	return Payload{path, s[1], size}, err
}
func (r *Repo) setBaseline(p Payload) error {
	return atomicFile(filepath.Join(r.State, "baseline", recordName(p.Path)), encode(p.Path, p.Hash, strconv.FormatInt(p.Size, 10)))
}
