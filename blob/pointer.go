// Package blob describes external payloads for muh-disk's Git metadata.
package blob

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"

	"github.com/UberDever/muh-sexpr"
)

// Pointer streams a payload and returns its canonical muh-sexpr pointer.
func Pointer(src io.Reader) (string, error) {
	hash := sha256.New()
	size, err := io.Copy(hash, src)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	enc := muhsexpr.NewEncoder(&out)
	enc.BeginGroupWithSigil('b')
	enc.Chunk([]byte("sha256"))
	enc.Chunk([]byte(hex.EncodeToString(hash.Sum(nil))))
	enc.Chunk([]byte("size"))
	enc.Chunk([]byte(strconv.FormatInt(size, 10)))
	enc.EndGroup()
	return out.String() + "\n", enc.Finish()
}
