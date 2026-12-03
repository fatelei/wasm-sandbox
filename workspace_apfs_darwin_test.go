package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAPFSWorkspace(t *testing.T) {
	modulePath := os.Getenv("WASM_APFS_TEST_MODULE")
	if modulePath == "" {
		t.Skip("set WASM_APFS_TEST_MODULE to run tests with macOS disk image mounting")
	}
	module, err := os.ReadFile(modulePath)
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	options := Options{
		WorkspaceParent: parent, WorkspaceBackend: "apfs", WorkspaceImageMiB: 64,
		WorkspaceInodes: 2, Args: []string{"retained"},
	}

	t.Run("artifacts", func(t *testing.T) {
		result, err := Run(t.Context(), module, options)
		if err != nil || result.ExitCode != 0 || result.WorkspaceQuotaExceeded {
			t.Fatalf("guest failed: %+v, err=%v", result, err)
		}
		requireDetachedImage(t, result, 64)
		mount := t.TempDir()
		_, err = runDiskTool(t.Context(), nil, "/usr/bin/hdiutil", "attach", "-readonly",
			"-nobrowse", "-noautoopen", "-mountpoint", mount, result.WorkImage)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := detachImageIfAttached(ctx, result.WorkImage); err != nil {
				t.Error(err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		artifact := filepath.Join(mount, "work", "artifacts", "result.txt")
		if data, err := os.ReadFile(artifact); err != nil || string(data) != "retained" {
			t.Fatalf("artifact = %q, err = %v", data, err)
		}
	})

	t.Run("inode limit", func(t *testing.T) {
		opts := options
		opts.WorkspaceInodes = 1
		result, err := Run(t.Context(), module, opts)
		if err != nil || result.ExitCode == 0 || !result.WorkspaceQuotaExceeded {
			t.Fatalf("expected inode quota rejection: %+v, err=%v", result, err)
		}
		requireDetachedImage(t, result, 64)
	})

	t.Run("deadline", func(t *testing.T) {
		loop := decode(t, commandHeader+exportStart+"0a0901070003400c000b0b")
		opts := options
		opts.Timeout = 200 * time.Millisecond
		result, err := Run(t.Context(), loop, opts)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected guest timeout, got %v", err)
		}
		requireDetachedImage(t, result, 64)
	})

	t.Run("physical capacity", func(t *testing.T) {
		work, err := newWorkspace(t.Context(), parent, "apfs", 64)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := work.close(); err != nil {
				t.Error(err)
			}
		})
		file, err := os.Create(filepath.Join(work.guest, "fill"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		block := bytes.Repeat([]byte{0x5a}, 1<<20)
		var written int
		for written < 64<<20 {
			n, err := file.Write(block)
			written += n
			if err != nil {
				if !errors.Is(err, syscall.ENOSPC) || written == 0 {
					t.Fatalf("wrote %d bytes before unexpected error: %v", written, err)
				}
				t.Logf("APFS refused further writes after %d bytes", written)
				requireFixedImage(t, work.image, 64)
				return
			}
		}
		t.Fatal("APFS did not fill below its image capacity")
	})
}

func requireDetachedImage(t *testing.T, result Result, imageMiB int64) {
	t.Helper()
	if result.WorkDir != "" || result.WorkImage == "" {
		t.Fatalf("expected a retained image, got work_dir=%q work_image=%q", result.WorkDir, result.WorkImage)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(result.WorkImage), "mount")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mount path still exists or could not be inspected: %v", err)
	}
	requireFixedImage(t, result.WorkImage, imageMiB)
}

func requireFixedImage(t *testing.T, path string, imageMiB int64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	capacity := imageMiB << 20
	if info.Size() != capacity || stat.Blocks*512 > capacity {
		t.Fatalf("image capacity %d, file size %d and allocated bytes %d", capacity, info.Size(), stat.Blocks*512)
	}
}
