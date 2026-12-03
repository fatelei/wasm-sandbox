// Command wasm-sandbox-docker runs a WASI module through a disposable worker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/fatelei/wasm-sandbox"
	"github.com/fatelei/wasm-sandbox/dockerworker"
)

func main() {
	os.Exit(run())
}

func run() int {
	image := flag.String("image", "wasi-worker:local", "trusted locally built worker image")
	artifacts := flag.String("artifacts", "", "existing directory for retained task archives")
	limits := dockerworker.Limits{}
	flag.Int64Var(&limits.CPUMillis, "cpu-millis", 500, "CPU limit in thousandths of a core")
	flag.Int64Var(&limits.MemoryMiB, "memory-mib", 128, "container memory cap in MiB")
	flag.Int64Var(&limits.DiskMiB, "disk-mib", 16, "tmpfs work space cap in MiB")
	flag.Int64Var(&limits.Inodes, "inodes", 1024, "guest file and directory limit")
	flag.DurationVar(&limits.Timeout, "timeout", 3*time.Second, "guest execution deadline")
	flag.Parse()
	if *artifacts == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "Usage: wasm-sandbox-docker -artifacts DIR [flags] module.wasm [guest args...]")
		return 2
	}
	wasm, err := readModule(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := dockerworker.Run(ctx, dockerworker.Config{Image: *image, ArtifactDir: *artifacts}, limits, wasm, flag.Args()[1:])
	if err != nil {
		if result.Error == "" {
			result.Error = err.Error()
		} else {
			result.Error += "\n" + err.Error()
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if result.Error != "" || result.ExitCode == nil || *result.ExitCode != 0 {
		return 1
	}
	return 0
}

func readModule(path string) ([]byte, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, errors.New("module must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, sandbox.MaxModuleBytes+1))
}
