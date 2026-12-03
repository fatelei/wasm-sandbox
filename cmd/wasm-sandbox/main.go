package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/fatelei/wasm-sandbox"
)

func main() {
	os.Exit(run())
}

func run() int {
	input := flag.String("input", "", "host directory exposed as read-only /input")
	workspace := flag.String("workspace-parent", "", "host directory for per-run writable workspaces")
	workspaceBackend := flag.String("workspace-backend", "", "workspace backend: fuse, directory, or apfs")
	workspaceImage := flag.Int64("workspace-image-mib", 0, "fixed disk image size in MiB for the macOS APFS backend")
	workspaceBytes := flag.Int64("workspace-bytes", 0, "maximum logical bytes in workspace files (0 disables)")
	workspaceInodes := flag.Int64("workspace-inodes", 0, "maximum files and directories in workspace (0 disables)")
	timeout := flag.Duration("timeout", 3*time.Second, "guest execution deadline")
	memory := flag.Uint64("memory-mib", 64, "guest linear memory limit in MiB")
	output := flag.Int("output-bytes", 1<<20, "maximum bytes per output stream")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: wasm-sandbox [flags] module.wasm [guest args...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 || *memory == 0 || *memory > 4096 || *timeout <= 0 || *output <= 0 {
		flag.Usage()
		return 2
	}

	wasm, err := readModule(flag.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot read module: %q\n", err.Error())
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, runErr := sandbox.Run(ctx, wasm, sandbox.Options{
		InputDir:          *input,
		WorkspaceParent:   *workspace,
		WorkspaceBackend:  *workspaceBackend,
		WorkspaceImageMiB: *workspaceImage,
		WorkspaceBytes:    *workspaceBytes,
		WorkspaceInodes:   *workspaceInodes,
		Args:              flag.Args()[1:],
		Timeout:           *timeout,
		MemoryMiB:         uint32(*memory),
		OutputBytes:       *output,
	})

	response := struct {
		Stdout                 string  `json:"stdout_base64"`
		Stderr                 string  `json:"stderr_base64"`
		ExitCode               *uint32 `json:"exit_code,omitempty"`
		Error                  string  `json:"error,omitempty"`
		WorkDir                string  `json:"work_dir,omitempty"`
		WorkImage              string  `json:"work_image,omitempty"`
		WorkspaceQuotaExceeded bool    `json:"workspace_quota_exceeded,omitempty"`
	}{
		Stdout:                 base64.StdEncoding.EncodeToString(result.Stdout),
		Stderr:                 base64.StdEncoding.EncodeToString(result.Stderr),
		WorkDir:                result.WorkDir,
		WorkImage:              result.WorkImage,
		WorkspaceQuotaExceeded: result.WorkspaceQuotaExceeded,
	}
	if runErr == nil {
		response.ExitCode = &result.ExitCode
	} else {
		response.Error = runErr.Error()
	}
	if err := json.NewEncoder(os.Stdout).Encode(response); err != nil {
		fmt.Fprintf(os.Stderr, "cannot write result: %q\n", err.Error())
		return 1
	}
	if runErr != nil || result.ExitCode != 0 {
		return 1
	}
	return 0
}

func readModule(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, sandbox.MaxModuleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > sandbox.MaxModuleBytes {
		return nil, fmt.Errorf("module exceeds %d bytes", sandbox.MaxModuleBytes)
	}
	return data, nil
}
