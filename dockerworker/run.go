// Package dockerworker runs each WASI job in a disposable Linux Docker container.
package dockerworker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fatelei/wasm-sandbox"
)

const (
	// ResultEntry names the result manifest at the start of the artifact tar.
	ResultEntry = "result.json"
	// WorkspaceParent is the tmpfs mount inside the worker container.
	WorkspaceParent = "/workspace"
	lifecycleGrace  = 15 * time.Second
	maxManifestSize = 4 << 20
)

// Config names a trusted local worker image and an existing host artifact directory.
type Config struct {
	Image       string
	ArtifactDir string
}

// Limits are the resources granted to one job. CPUMillis is measured in
// thousandths of one CPU. DiskMiB is the size of the worker's workspace tmpfs.
type Limits struct {
	CPUMillis int64
	MemoryMiB int64
	DiskMiB   int64
	Inodes    int64
	Timeout   time.Duration
}

// Result contains the guest outcome and host path of the retained tar archive.
// Guest errors, including a timeout, can still have an artifact archive.
type Result struct {
	ArtifactArchive        string  `json:"artifact_archive,omitempty"`
	ExitCode               *uint32 `json:"exit_code,omitempty"`
	Error                  string  `json:"error,omitempty"`
	TimedOut               bool    `json:"timed_out,omitempty"`
	OOMKilled              bool    `json:"oom_killed,omitempty"`
	WorkspaceQuotaExceeded bool    `json:"workspace_quota_exceeded,omitempty"`
	Stdout                 string  `json:"stdout_base64"`
	Stderr                 string  `json:"stderr_base64"`
}

// Run launches the worker, collects its tar stream, and removes its container.
// The supplied context can impose a strict outer deadline, including Docker
// startup and export. Cleanup is attempted independently of cancellation.
func Run(ctx context.Context, cfg Config, limits Limits, wasm []byte, guestArgs []string) (result Result, err error) {
	if len(wasm) == 0 || len(wasm) > sandbox.MaxModuleBytes {
		return result, fmt.Errorf("module size must be between 1 and %d bytes", sandbox.MaxModuleBytes)
	}
	maxTarSize, err := limits.archiveLimit()
	if err != nil {
		return result, err
	}
	if cfg.Image == "" || strings.HasPrefix(cfg.Image, "-") || cfg.ArtifactDir == "" {
		return result, errors.New("trusted image name and artifact directory are required")
	}
	dir, err := filepath.Abs(cfg.ArtifactDir)
	if err != nil {
		return result, err
	}
	name := "wasi-job-" + strings.ToLower(rand.Text())
	staged, err := os.CreateTemp(dir, "."+name+"-*.partial")
	if err != nil {
		return result, fmt.Errorf("stage artifact archive: %w", err)
	}
	defer os.Remove(staged.Name())
	defer staged.Close()

	ctx, stop := context.WithTimeout(ctx, limits.Timeout+lifecycleGrace)
	defer stop()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		output, removeErr := exec.CommandContext(cleanup, "docker", "container", "rm", "--force", name).CombinedOutput()
		if removeErr != nil && !strings.Contains(string(output), "No such container: "+name) {
			err = errors.Join(err, fmt.Errorf("remove worker container %s: %w (%s)", name, removeErr, strings.TrimSpace(string(output))))
		}
	}()

	create := exec.CommandContext(ctx, "docker", createArgs(cfg, limits, name, guestArgs)...)
	create.WaitDelay = 2 * time.Second
	if output, createErr := create.CombinedOutput(); createErr != nil {
		result.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return result, commandError(ctx, "create worker", createErr, output)
	}
	start := exec.CommandContext(ctx, "docker", "container", "start", "--attach", "--interactive", name)
	start.WaitDelay = 2 * time.Second
	start.Stdin = bytes.NewReader(wasm)
	start.Stdout = &limitedWriter{writer: staged, remaining: maxTarSize}
	var stderr bytes.Buffer
	start.Stderr = &limitedWriter{writer: &stderr, remaining: 64 << 10}
	if startErr := start.Run(); startErr != nil {
		result.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		if ctx.Err() == nil {
			output, err := exec.CommandContext(ctx, "docker", "container", "inspect", "--format", "{{.State.OOMKilled}}", name).Output()
			result.OOMKilled = err == nil && strings.TrimSpace(string(output)) == "true"
		}
		return result, commandError(ctx, "run worker", startErr, stderr.Bytes())
	}
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return result, err
	}
	result, err = readResultArchive(staged)
	if err != nil {
		return Result{}, fmt.Errorf("read worker result: %w", err)
	}
	if err := staged.Close(); err != nil {
		return result, err
	}
	archive := filepath.Join(dir, name+".tar")
	if err := os.Rename(staged.Name(), archive); err != nil {
		return result, fmt.Errorf("retain artifact archive: %w", err)
	}
	result.ArtifactArchive = archive
	return result, nil
}

func (l Limits) archiveLimit() (int64, error) {
	const mib = int64(1 << 20)
	const tarPerInode = int64(16 << 10)
	if l.CPUMillis < 10 || l.CPUMillis > math.MaxInt64/1_000_000 ||
		l.MemoryMiB < 6 || l.MemoryMiB > math.MaxInt64/mib ||
		l.DiskMiB < 1 || l.DiskMiB > (math.MaxInt64-maxManifestSize)/mib ||
		l.Inodes < 1 || l.Inodes > (math.MaxInt64-maxManifestSize-l.DiskMiB*mib)/tarPerInode ||
		l.Timeout <= 0 || l.Timeout > time.Duration(math.MaxInt64)-lifecycleGrace {
		return 0, errors.New("invalid worker limits: need at least 10 CPU millis, 6 MiB memory, 1 MiB disk, 1 inode, and positive timeout; limits must fit in int64")
	}
	return l.DiskMiB*mib + l.Inodes*tarPerInode + maxManifestSize, nil
}

func createArgs(cfg Config, l Limits, name string, guestArgs []string) []string {
	cpus := fmt.Sprintf("%d.%03d", l.CPUMillis/1000, l.CPUMillis%1000)
	memory := strconv.FormatInt(l.MemoryMiB, 10) + "m"
	// Reserve inodes for the tmpfs root, the task directory and the guest root.
	tmpfs := fmt.Sprintf("%s:rw,noexec,nosuid,nodev,size=%dm,nr_inodes=%d,mode=0700,uid=65532,gid=65532", WorkspaceParent, l.DiskMiB, l.Inodes+3)
	args := []string{"container", "create", "--pull=never", "--name", name,
		"--label", "org.example.wasi-worker=managed", "--interactive",
		"--network=none", "--ipc=none", "--read-only", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--user=65532:65532", "--pids-limit=64",
		"--log-driver=none", "--cpus", cpus, "--memory", memory, "--memory-swap", memory,
		"--tmpfs", tmpfs, cfg.Image,
		"-disk-mib", strconv.FormatInt(l.DiskMiB, 10), "-inodes", strconv.FormatInt(l.Inodes, 10),
		"-guest-memory-mib", strconv.FormatInt(min(l.MemoryMiB/2, 4096), 10),
		"-timeout", l.Timeout.String(), "--",
	}
	return append(args, guestArgs...)
}

func readResultArchive(src io.Reader) (Result, error) {
	var result Result
	reader := tar.NewReader(src)
	header, err := reader.Next()
	if err != nil {
		return result, err
	}
	if header.Name != ResultEntry || header.Typeflag != tar.TypeReg || header.Size > maxManifestSize {
		return result, errors.New("invalid result manifest")
	}
	if err := json.NewDecoder(reader).Decode(&result); err != nil {
		return result, err
	}
	for {
		_, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return result, nil
		}
		if err != nil {
			return Result{}, err
		}
	}
}

func commandError(ctx context.Context, action string, err error, output []byte) error {
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	return fmt.Errorf("%s: %w (%s)", action, err, strings.TrimSpace(string(output)))
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("worker stream exceeded its byte limit")
	}
	n, err := w.writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}
