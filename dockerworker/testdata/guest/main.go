// Command guest exercises the Docker worker through its WASI interface.
package main

import (
	"fmt"
	"os"
)

func main() {
	switch os.Args[1] {
	case "artifact":
		check(os.Mkdir("/work/artifacts", 0o700))
		check(os.WriteFile("/work/artifacts/result.txt", []byte("worker artifact\n"), 0o600))
	case "disk":
		// Each one-byte file consumes a tmpfs page but almost no logical bytes.
		for i := range 600 {
			path := fmt.Sprintf("/work/file-%03d", i)
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				fmt.Fprintln(os.Stdout, i)
				os.Exit(7)
			}
		}
	case "timeout":
		check(os.WriteFile("/work/before-timeout.txt", []byte("retained\n"), 0o600))
		for {
		}
	case "oom":
		block := make([]byte, 8<<20)
		for i := 0; i < len(block); i += 4096 {
			block[i] = 1
		}
		file, err := os.Create("/work/memory")
		check(err)
		// The write cap is greater than the container memory cap.
		for range 12 {
			_, err := file.Write(block)
			check(err)
		}
		check(file.Close())
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
