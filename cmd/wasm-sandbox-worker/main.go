// Command wasm-sandbox-worker executes one WASI job and writes a tar stream.
package main

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/fatelei/wasm-sandbox"
	"github.com/fatelei/wasm-sandbox/dockerworker"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	disk := flag.Int64("disk-mib", 0, "guest logical storage limit, in MiB")
	inodes := flag.Int64("inodes", 0, "guest file and directory limit")
	memory := flag.Uint64("guest-memory-mib", 0, "guest linear memory limit, in MiB")
	timeout := flag.Duration("timeout", 0, "guest execution timeout")
	flag.Parse()
	if *disk < 1 || *disk > math.MaxInt64/(1<<20) || *inodes < 1 || *inodes > math.MaxInt64-3 || *timeout <= 0 || *memory < 1 || *memory > 4096 {
		return errors.New("invalid worker limits")
	}
	if err := verifyWorkspace(*disk*(1<<20), *inodes+3); err != nil {
		return err
	}
	wasm, err := io.ReadAll(io.LimitReader(os.Stdin, sandbox.MaxModuleBytes+1))
	if err != nil {
		return fmt.Errorf("read WASI module: %w", err)
	}
	if len(wasm) == 0 || len(wasm) > sandbox.MaxModuleBytes {
		return errors.New("invalid WASI module size")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, runErr := sandbox.Run(ctx, wasm, sandbox.Options{
		WorkspaceParent:  dockerworker.WorkspaceParent,
		WorkspaceBackend: "directory",
		WorkspaceBytes:   *disk * (1 << 20),
		WorkspaceInodes:  *inodes,
		MemoryMiB:        uint32(*memory),
		Timeout:          *timeout,
		Args:             flag.Args(),
	})

	manifest := dockerworker.Result{
		Stdout:                 base64.StdEncoding.EncodeToString(result.Stdout),
		Stderr:                 base64.StdEncoding.EncodeToString(result.Stderr),
		WorkspaceQuotaExceeded: result.WorkspaceQuotaExceeded,
	}
	if runErr != nil {
		manifest.Error = runErr.Error()
		manifest.TimedOut = errors.Is(runErr, context.DeadlineExceeded)
	} else {
		manifest.ExitCode = &result.ExitCode
	}
	return writeArchive(os.Stdout, manifest, result.WorkDir)
}

func writeArchive(dst io.Writer, result dockerworker.Result, workspace string) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(dst)
	if err := archive.WriteHeader(&tar.Header{Name: dockerworker.ResultEntry, Mode: 0o600, Size: int64(len(data))}); err != nil {
		return err
	}
	if _, err := archive.Write(data); err != nil {
		return err
	}
	if workspace != "" {
		if err := filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || path == workspace {
				return err
			}
			return archiveEntry(archive, workspace, path, entry)
		}); err != nil {
			return fmt.Errorf("archive workspace: %w", err)
		}
	}
	return archive.Close()
}

func archiveEntry(archive *tar.Writer, workspace, path string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported artifact type at %q", entry.Name())
	}
	relative, err := filepath.Rel(workspace, path)
	if err != nil {
		return err
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	header.Name = "work/" + filepath.ToSlash(relative)
	permissions := info.Mode().Perm()
	required := fs.FileMode(0o400)
	if info.IsDir() {
		header.Name += "/"
		required |= 0o100
	}
	// The worker owns the files; make even mode-000 guest output readable.
	if permissions&required != required {
		if err := os.Chmod(path, permissions|required); err != nil {
			return err
		}
	}
	if err := archive.WriteHeader(header); err != nil || info.IsDir() {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.CopyN(archive, file, info.Size())
	return err
}
