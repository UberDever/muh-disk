package main

import (
	"fmt"
	"os"

	"github.com/UberDever/muh-disk/blob"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "pointer" {
		fmt.Fprintln(os.Stderr, "usage: muh-disk pointer FILE")
		os.Exit(2)
	}
	if err := printPointer(os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func printPointer(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	record, err := blob.Pointer(file)
	if err != nil {
		return err
	}
	_, err = fmt.Print(record)
	return err
}
