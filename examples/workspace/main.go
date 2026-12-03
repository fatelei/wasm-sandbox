// Command workspace writes an artifact to a task's WASI workspace.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: guest <message>")
		os.Exit(2)
	}
	if err := writeArtifact(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeArtifact(message string) error {
	if err := os.Mkdir("/work/artifacts", 0o700); err != nil {
		return err
	}
	if err := os.WriteFile("/work/artifacts/result.tmp", []byte(message), 0o600); err != nil {
		return err
	}
	return os.Rename("/work/artifacts/result.tmp", "/work/artifacts/result.txt")
}
