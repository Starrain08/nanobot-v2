// Command gen refreshes the embedded copy of main.go used by package prio.
//
//	go generate ./plugin/prio
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	src := filepath.Join("..", "..", "cmd", "nanobot", "main.go")
	dst := filepath.Join("ref", "main.go.txt")
	b, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll("ref", 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write:", err)
		os.Exit(1)
	}
	fmt.Println("wrote", dst, len(b), "bytes")
}
