// Command wasm-sandbox-mcp exposes the local APFS WASI runner over MCP stdio.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fatelei/wasm-sandbox"
)

type testArgs struct {
	Module     string   `json:"module" jsonschema:"WASI Preview 1 .wasm file relative to the configured module directory"`
	APFSMiB    int64    `json:"apfs_mib" jsonschema:"Fixed APFS image capacity in MiB, at least 64 and within the server limit"`
	InodeLimit int64    `json:"inode_limit" jsonschema:"Positive maximum number of files and directories in /work, excluding its root"`
	Args       []string `json:"args,omitempty" jsonschema:"Optional arguments passed to the guest"`
	TimeoutMS  int64    `json:"timeout_ms,omitempty" jsonschema:"Guest execution timeout in milliseconds, defaults to 3000"`
}

type testResult struct {
	WorkImage     string  `json:"work_image,omitempty" jsonschema:"Path to the retained APFS artifact image"`
	ImageDetached *bool   `json:"image_detached,omitempty" jsonschema:"Whether teardown confirmed the APFS image was detached"`
	ExitCode      *uint32 `json:"exit_code,omitempty"`
	QuotaExceeded bool    `json:"workspace_quota_exceeded,omitempty"`
	Error         string  `json:"error,omitempty"`
	Stdout        string  `json:"stdout_base64"`
	Stderr        string  `json:"stderr_base64"`
}

type testRunner struct {
	moduleRoot     *os.Root
	artifactParent string
	maxImageMiB    int64
}

func main() {
	if err := serve(); err != nil {
		log.Fatal(err)
	}
}

func serve() error {
	moduleRoot := flag.String("module-root", "", "directory containing allowed WASI modules")
	artifacts := flag.String("artifact-parent", "", "existing directory in which to retain task images")
	maxImageMiB := flag.Int64("max-image-mib", 1024, "maximum permitted image capacity per call")
	flag.Parse()
	if runtime.GOOS != "darwin" {
		return errors.New("the APFS WASI test server requires macOS")
	}
	if *moduleRoot == "" || *artifacts == "" || *maxImageMiB < 64 || *maxImageMiB > math.MaxInt64/(1<<20) {
		return errors.New("provide -module-root, -artifact-parent, and a valid -max-image-mib (at least 64)")
	}
	root, err := os.OpenRoot(*moduleRoot)
	if err != nil {
		return fmt.Errorf("open module directory: %w", err)
	}
	defer root.Close()
	parent, err := filepath.Abs(*artifacts)
	if err != nil {
		return err
	}
	info, err := os.Stat(parent)
	if err != nil {
		return fmt.Errorf("open artifact directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("artifact parent must be a directory")
	}

	runner := testRunner{moduleRoot: root, artifactParent: parent, maxImageMiB: *maxImageMiB}
	server := mcp.NewServer(&mcp.Implementation{Name: "wasi-sandbox", Version: "1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "run_wasi_test",
		Description: "Run a local WASI Preview 1 module in a private macOS APFS image. Waits for teardown and returns the test exit code, captured output and retained work_image path. APFS capacity and inode limit are required per run.",
	}, runner.run)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.Run(ctx, &mcp.StdioTransport{})
}

func (r testRunner) run(ctx context.Context, _ *mcp.CallToolRequest, args testArgs) (*mcp.CallToolResult, testResult, error) {
	if args.APFSMiB < 64 || args.APFSMiB > r.maxImageMiB {
		return nil, testResult{}, fmt.Errorf("apfs_mib must be between 64 and %d", r.maxImageMiB)
	}
	if args.InodeLimit < 1 {
		return nil, testResult{}, errors.New("inode_limit must be positive")
	}
	if args.TimeoutMS < 0 || args.TimeoutMS > math.MaxInt64/int64(time.Millisecond) {
		return nil, testResult{}, errors.New("timeout_ms must be nonnegative and fit in a Go duration")
	}
	module, err := readModule(r.moduleRoot, args.Module)
	if err != nil {
		return nil, testResult{}, fmt.Errorf("read WASI module: %w", err)
	}

	result, runErr := sandbox.Run(ctx, module, sandbox.Options{
		WorkspaceParent:   r.artifactParent,
		WorkspaceBackend:  "apfs",
		WorkspaceImageMiB: args.APFSMiB,
		WorkspaceInodes:   args.InodeLimit,
		Args:              args.Args,
		Timeout:           time.Duration(args.TimeoutMS) * time.Millisecond,
	})
	output := testResult{
		WorkImage:     result.WorkImage,
		QuotaExceeded: result.WorkspaceQuotaExceeded,
		Stdout:        base64.StdEncoding.EncodeToString(result.Stdout),
		Stderr:        base64.StdEncoding.EncodeToString(result.Stderr),
	}
	if result.WorkImage != "" {
		output.ImageDetached = &result.WorkImageDetached
	}
	if runErr != nil {
		output.Error = runErr.Error()
	} else {
		output.ExitCode = &result.ExitCode
	}
	return nil, output, nil
}

func readModule(root *os.Root, path string) ([]byte, error) {
	if !filepath.IsLocal(path) || filepath.Ext(path) != ".wasm" {
		return nil, errors.New("module must be a relative .wasm path")
	}
	info, err := root.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("module must be a regular file")
	}
	file, err := root.OpenFile(path, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("module must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, sandbox.MaxModuleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > sandbox.MaxModuleBytes {
		return nil, fmt.Errorf("module exceeds %d bytes", sandbox.MaxModuleBytes)
	}
	return data, nil
}
