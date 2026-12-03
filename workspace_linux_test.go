package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFUSEWorkspace(t *testing.T) {
	modulePath := os.Getenv("WASM_FUSE_TEST_MODULE")
	if modulePath == "" {
		t.Skip("set WASM_FUSE_TEST_MODULE to the compiled examples/workspace guest to run with /dev/fuse")
	}
	module, err := os.ReadFile(modulePath)
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()

	t.Run("mount", func(t *testing.T) {
		work, err := newWorkspace(t.Context(), parent, "fuse", 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := work.close(); err != nil {
				t.Error(err)
			}
		})
		var info unix.Statfs_t
		if err := unix.Statfs(work.mount, &info); err != nil {
			t.Fatal(err)
		}
		if info.Type != unix.FUSE_SUPER_MAGIC {
			t.Fatalf("mount type %#x is not FUSE", info.Type)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		for _, message := range []string{"first", "second"} {
			t.Run(message, func(t *testing.T) {
				t.Parallel()
				result, err := Run(t.Context(), module, Options{
					WorkspaceParent: parent,
					WorkspaceBytes:  int64(len(message)),
					WorkspaceInodes: 2,
					Args:            []string{message},
				})
				if err != nil || result.ExitCode != 0 {
					t.Fatalf("run failed: %v, exit=%d, stderr=%q", err, result.ExitCode, result.Stderr)
				}
				data, err := os.ReadFile(filepath.Join(result.WorkDir, "artifacts", "result.txt"))
				if err != nil || string(data) != message {
					t.Fatalf("artifact = %q, err = %v", data, err)
				}
				requireUnmounted(t, result.WorkDir)
			})
		}
		t.Cleanup(func() {
			dirs, err := os.ReadDir(parent)
			if err != nil || len(dirs) != 3 {
				t.Errorf("expected one mount test directory and two distinct task directories, got %v, err = %v", dirs, err)
			}
		})
	})

	t.Run("quota", func(t *testing.T) {
		for _, opts := range []Options{
			{WorkspaceBytes: 2},
			{WorkspaceInodes: 1},
		} {
			opts.WorkspaceParent = parent
			opts.Args = []string{"oversized"}
			result, err := Run(t.Context(), module, opts)
			if err != nil || result.ExitCode == 0 || !result.WorkspaceQuotaExceeded {
				t.Fatalf("expected quota failure: %+v, err=%v", result, err)
			}
			requireUnmounted(t, result.WorkDir)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		loop := decode(t, commandHeader+exportStart+"0a0901070003400c000b0b")
		result, err := Run(t.Context(), loop, Options{WorkspaceParent: parent, Timeout: time.Second})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline, got %v", err)
		}
		requireUnmounted(t, result.WorkDir)
	})
}

func requireUnmounted(t *testing.T, workDir string) {
	t.Helper()
	if workDir == "" {
		t.Fatal("missing artifact directory")
	}
	mount := filepath.Join(filepath.Dir(workDir), "mount")
	if _, err := os.Lstat(mount); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mount path still exists or failed to stat: %v", err)
	}
}
