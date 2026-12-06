package blob

import (
	"strings"
	"testing"
)

func TestPointer(t *testing.T) {
	got, err := Pointer(strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	want := "b([6B]sha256[64B]ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad[4B]size[1B]3)\n"
	if got != want {
		t.Fatalf("pointer = %q, want %q", got, want)
	}
}
