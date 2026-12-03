// Package sandbox runs WebAssembly commands with explicitly granted WASI access.
package sandbox

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	goruntime "runtime"
	"time"

	"github.com/tetratelabs/wazero"
	wsys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

const (
	// MaxModuleBytes is the largest WebAssembly binary Run accepts.
	MaxModuleBytes = 16 << 20
	pageBytes      = 64 << 10
)

// ErrOutputLimit indicates that stdout or stderr exceeded its byte limit.
var ErrOutputLimit = errors.New("guest output limit exceeded")

// Options controls one invocation. Zero limits select the documented defaults.
type Options struct {
	// InputDir is an optional host directory exposed as read-only /input.
	InputDir string
	// WorkspaceParent enables a workspace and names an existing runner-controlled
	// directory in which to create a private task workspace.
	WorkspaceParent string
	// WorkspaceBackend is "fuse", "directory", or "apfs". The default is FUSE on Linux
	// and a native directory on macOS.
	WorkspaceBackend string
	// WorkspaceImageMiB sets the fixed image capacity for the macOS APFS backend.
	// The APFS backend requires at least 64 MiB.
	WorkspaceImageMiB int64
	// WorkspaceBytes limits the total logical size of regular files in /work.
	// Zero disables this limit.
	WorkspaceBytes int64
	// WorkspaceInodes limits files and directories in /work, excluding its root.
	// Zero disables this limit.
	WorkspaceInodes int64
	// Args are the arguments after argv[0], which is set to "guest".
	Args []string
	// Timeout defaults to 3 seconds.
	Timeout time.Duration
	// MemoryMiB caps guest linear memory and defaults to 64 MiB.
	MemoryMiB uint32
	// OutputBytes caps each output stream and defaults to 1 MiB.
	OutputBytes int
}

// Result contains the captured bytes, including partial output on failure.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode uint32
	// WorkDir is the retained host artifact directory, when created.
	// The caller owns removal of its enclosing task directory after unmount.
	WorkDir string
	// WorkImage is the retained APFS disk image, when the APFS backend was used.
	WorkImage string
	// WorkImageDetached reports successful teardown of the APFS image.
	WorkImageDetached bool
	// WorkspaceQuotaExceeded records whether an operation was denied by a quota.
	WorkspaceQuotaExceeded bool
}

// Run executes a WASI Preview 1 command. A guest proc_exit is reported in
// Result, while a trap, timeout, or host failure returns an error.
func Run(ctx context.Context, wasm []byte, opts Options) (result Result, err error) {
	if len(wasm) == 0 || len(wasm) > MaxModuleBytes {
		return result, fmt.Errorf("module size must be between 1 and %d bytes", MaxModuleBytes)
	}
	timeout := cmp.Or(opts.Timeout, 3*time.Second)
	memoryMiB := cmp.Or(opts.MemoryMiB, uint32(64))
	outputBytes := cmp.Or(opts.OutputBytes, 1<<20)
	if timeout < 0 || memoryMiB > 4096 || outputBytes < 0 {
		return result, errors.New("limits must be positive and linear memory must be at most 4096 MiB")
	}
	if opts.WorkspaceBytes < 0 || opts.WorkspaceInodes < 0 {
		return result, errors.New("workspace quotas must be nonnegative")
	}
	if opts.WorkspaceParent == "" && (opts.WorkspaceBackend != "" || opts.WorkspaceBytes > 0 || opts.WorkspaceInodes > 0 || opts.WorkspaceImageMiB != 0) {
		return result, errors.New("workspace backend and quotas require a workspace parent")
	}
	backend := opts.WorkspaceBackend
	if backend == "" {
		backend = "fuse"
		if goruntime.GOOS == "darwin" {
			backend = "directory"
		}
	}
	if backend != "fuse" && backend != "directory" && backend != "apfs" {
		return result, fmt.Errorf("unknown workspace backend %q", backend)
	}
	if backend == "apfs" {
		if opts.WorkspaceImageMiB < 64 || opts.WorkspaceImageMiB > math.MaxInt64/(1<<20) {
			return result, errors.New("APFS image capacity must be at least 64 MiB and fit in int64 bytes")
		}
	} else if opts.WorkspaceImageMiB != 0 {
		return result, errors.New("workspace image capacity requires the APFS backend")
	}
	if backend != "apfs" {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, timeout)
		defer stop()
	}

	filesystems := wazero.NewFSConfig()
	if opts.InputDir != "" {
		root, err := os.OpenRoot(opts.InputDir)
		if err != nil {
			return result, fmt.Errorf("open input directory: %w", err)
		}
		defer root.Close()
		filesystems = filesystems.WithFSMount(root.FS(), "/input")
	}

	var work *workspace
	var quota *quotaFS
	defer func() {
		if quota != nil {
			quota.mu.Lock()
			result.WorkspaceQuotaExceeded = quota.exceeded
			quota.mu.Unlock()
		}
		if work != nil {
			closeErr := work.close()
			result.WorkImageDetached = result.WorkImage != "" && closeErr == nil
			err = errors.Join(err, closeErr)
		}
	}()
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(memoryMiB*(1<<20/pageBytes)))
	defer runtime.Close(context.WithoutCancel(ctx))

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		return result, fmt.Errorf("initialize WASI: %w", err)
	}
	module, err := runtime.CompileModule(ctx, wasm)
	if err != nil {
		return result, fmt.Errorf("compile module: %w", err)
	}
	if _, ok := module.ExportedFunctions()["_start"]; !ok {
		return result, errors.New("expected a WASI command exporting _start")
	}

	if opts.WorkspaceParent != "" {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := checkWorkspaceParent(opts.InputDir, opts.WorkspaceParent); err != nil {
			return result, err
		}
		work, err = newWorkspace(ctx, opts.WorkspaceParent, backend, opts.WorkspaceImageMiB)
		if err != nil {
			return result, err
		}
		result.WorkDir = work.files
		result.WorkImage = work.image
		var workFS wsys.FS = writableWorkspace(work.guest)
		if opts.WorkspaceBytes > 0 || opts.WorkspaceInodes > 0 {
			quota = newQuotaFS(workFS, opts.WorkspaceBytes, opts.WorkspaceInodes)
			workFS = quota
		}
		filesystems = filesystems.(sysfs.FSConfig).WithSysFSMount(workFS, "/work")
	}

	if backend == "apfs" {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, timeout)
		defer stop()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stdout := &limitedOutput{remaining: outputBytes, cancel: cancel}
	stderr := &limitedOutput{remaining: outputBytes, cancel: cancel}
	defer func() {
		result.Stdout = stdout.buf.Bytes()
		result.Stderr = stderr.buf.Bytes()
	}()
	config := wazero.NewModuleConfig().
		WithName("").
		WithArgs(append([]string{"guest"}, opts.Args...)...).
		WithStdout(stdout).
		WithStderr(stderr)

	_, err = runtime.InstantiateModule(ctx, module, config.WithFSConfig(filesystems))
	if cause := context.Cause(ctx); cause != nil {
		return result, cause
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		result.ExitCode = exit.ExitCode()
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("execute module: %w", err)
	}
	return result, nil
}

type limitedOutput struct {
	buf       bytes.Buffer
	remaining int
	cancel    context.CancelCauseFunc
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		n, _ := w.buf.Write(p[:w.remaining])
		w.remaining = 0
		w.cancel(ErrOutputLimit)
		return n, ErrOutputLimit
	}
	w.remaining -= len(p)
	return w.buf.Write(p)
}
