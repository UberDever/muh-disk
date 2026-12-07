// Package metadataformat versions the shared registry independently of app releases.
package metadataformat

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// Headerless native records and peers predate the first explicit version.
const Current = "1"
const Legacy = "1"
const HTTPHeader = "Muh-Disk-Metadata-Format"
const declaration = "# muh-disk-format"
const Preamble = declaration + " " + Current + "\n"

func Check(version string) error {
	if version != Current {
		return fmt.Errorf("unsupported muh-disk metadata format %q (this app reads %s); update muh-disk", version, Current)
	}
	return nil
}

// CheckRecord reads the leading S-expression comments only. Chunk payloads
// are arbitrary bytes and may themselves contain text resembling a header.
func CheckRecord(raw []byte) error {
	version := Legacy
	declared := false
	for {
		raw = bytes.TrimLeft(raw, " \t\r\n\v\f")
		if len(raw) == 0 || raw[0] != '#' {
			return Check(version)
		}
		line, rest, _ := bytes.Cut(raw, []byte{'\n'})
		raw = rest
		fields := strings.Fields(string(line))
		if len(fields) < 2 || fields[0] != "#" || fields[1] != "muh-disk-format" {
			continue
		}
		if declared || len(fields) != 3 {
			return errors.New("invalid or duplicate muh-disk metadata format declaration")
		}
		declared, version = true, fields[2]
	}
}
