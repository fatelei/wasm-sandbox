package dockerworker

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDockerWorkerIntegration(t *testing.T) {
	image := os.Getenv("WASM_DOCKER_TEST_IMAGE")
	module := os.Getenv("WASM_DOCKER_TEST_MODULE")
	if image == "" && module == "" {
		t.Skip("run scripts/test-docker-worker.sh to enable Docker integration tests")
	}
	if image == "" || module == "" {
		t.Fatal("WASM_DOCKER_TEST_IMAGE and WASM_DOCKER_TEST_MODULE must both be set")
	}
	wasm, err := os.ReadFile(module)
	if err != nil {
		t.Fatal(err)
	}
	limits := Limits{CPUMillis: 750, MemoryMiB: 128, DiskMiB: 4, Inodes: 2, Timeout: 10 * time.Second}
	t.Run("docker resource configuration", func(t *testing.T) {
		dockerLimits(t, image, limits)
	})
	t.Run("artifact", func(t *testing.T) {
		job := runIntegrationJob(t, image, limits, wasm, "artifact")
		requireGuestExit(t, job, 0)
		if content := archiveEntry(t, job, "work/artifacts/result.txt"); string(content) != "worker artifact\n" {
			t.Fatalf("unexpected artifact contents %q", content)
		}
		var manifest Result
		if err := json.Unmarshal(archiveEntry(t, job, ResultEntry), &manifest); err != nil {
			t.Fatal(err)
		}
		requireGuestExit(t, manifest, 0)
	})
	t.Run("inode quota", func(t *testing.T) {
		strict := limits
		strict.Inodes = 1
		job := runIntegrationJob(t, image, strict, wasm, "artifact")
		requireGuestExit(t, job, 1)
		if !job.WorkspaceQuotaExceeded {
			t.Fatalf("missing inode quota rejection: %+v", job)
		}
		archiveEntry(t, job, "work/artifacts/")
	})
	t.Run("kernel disk quota", func(t *testing.T) {
		strict := limits
		strict.DiskMiB, strict.Inodes = 1, 1024
		job := runIntegrationJob(t, image, strict, wasm, "disk")
		requireGuestExit(t, job, 7)
		data, err := base64.StdEncoding.DecodeString(job.Stdout)
		if err != nil {
			t.Fatal(err)
		}
		written, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || written < 1 || written > 256 || job.WorkspaceQuotaExceeded {
			t.Fatalf("expected kernel disk limit after at most 256 one-byte files, got %q and %+v", data, job)
		}
		if data := archiveEntry(t, job, fmt.Sprintf("work/file-%03d", written-1)); string(data) != "x" {
			t.Fatalf("missing file written before the disk limit: %q", data)
		}
	})
	t.Run("timeout and cleanup", func(t *testing.T) {
		strict := limits
		strict.Timeout = 4 * time.Second
		job := runIntegrationJob(t, image, strict, wasm, "timeout")
		if !job.TimedOut || job.ExitCode != nil {
			t.Fatalf("expected WASI timeout: %+v", job)
		}
		if data := archiveEntry(t, job, "work/before-timeout.txt"); string(data) != "retained\n" {
			t.Fatalf("missing artifact written before timeout: %q", data)
		}
	})
	t.Run("container memory quota", func(t *testing.T) {
		strict := limits
		strict.MemoryMiB, strict.DiskMiB = 48, 96
		dir := t.TempDir()
		job, err := Run(t.Context(), Config{Image: image, ArtifactDir: dir}, strict, wasm, []string{"oom"})
		if err == nil || !job.OOMKilled || job.ArtifactArchive != "" {
			t.Fatalf("expected container OOM without a published archive: %+v, %v", job, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("found incomplete archives after OOM: %v, %v", entries, err)
		}
		if output := dockerOutput(t, "container", "ls", "-aq", "--filter", "ancestor="+image, "--filter", "label=org.example.wasi-worker=managed"); output != "" {
			t.Fatalf("found worker containers after OOM: %s", output)
		}
	})
}

func dockerLimits(t *testing.T, image string, limits Limits) {
	t.Helper()
	name := "wasi-ci-probe-" + strings.ToLower(rand.Text())
	args := createArgs(Config{Image: image}, limits, name, []string{"artifact"})
	id := dockerOutput(t, args...)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "docker", "container", "rm", "--force", id).CombinedOutput(); err != nil {
			t.Errorf("remove configuration probe: %v: %s", err, out)
		}
	})
	var config struct {
		NanoCpus   int64
		Memory     int64
		MemorySwap int64
		Tmpfs      map[string]string
	}
	if err := json.Unmarshal([]byte(dockerOutput(t, "container", "inspect", "--format", "{{json .HostConfig}}", id)), &config); err != nil {
		t.Fatal(err)
	}
	if config.NanoCpus != limits.CPUMillis*1_000_000 ||
		config.Memory != limits.MemoryMiB<<20 || config.MemorySwap != config.Memory ||
		!strings.Contains(config.Tmpfs[WorkspaceParent], fmt.Sprintf("size=%dm,nr_inodes=%d", limits.DiskMiB, limits.Inodes+3)) {
		t.Fatalf("unexpected Docker resource configuration: %+v", config)
	}
}

func runIntegrationJob(t *testing.T, image string, limits Limits, wasm []byte, arg string) Result {
	t.Helper()
	dir := t.TempDir()
	job, err := Run(t.Context(), Config{Image: image, ArtifactDir: dir}, limits, wasm, []string{arg})
	if err != nil {
		t.Fatalf("run worker: %v (result: %+v)", err, job)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(job.ArtifactArchive) {
		t.Fatalf("expected a single complete archive, got %v, err=%v", entries, err)
	}
	name := strings.TrimSuffix(filepath.Base(job.ArtifactArchive), ".tar")
	if output := dockerOutput(t, "container", "ls", "-aq", "--filter", "name="+name); output != "" {
		t.Fatalf("container %s was left behind: %s", name, output)
	}
	return job
}

func dockerOutput(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func requireGuestExit(t *testing.T, job Result, code uint32) {
	t.Helper()
	if job.ExitCode == nil || *job.ExitCode != code {
		t.Fatalf("expected guest exit %d: %+v", code, job)
	}
}

func archiveEntry(t *testing.T, job Result, name string) []byte {
	t.Helper()
	file, err := os.Open(job.ArtifactArchive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			t.Fatalf("archive does not contain %s", name)
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == name {
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
	}
}
