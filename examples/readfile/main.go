// Command readfile is a small WASI guest demonstrating the /input mount.
package main

import (
	"fmt"
	"os"
)

func main() {
	text, err := os.ReadFile("/input/message.txt")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if _, err := os.Stdout.Write(text); err != nil {
		os.Exit(3)
	}
}
