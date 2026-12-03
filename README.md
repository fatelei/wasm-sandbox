# Go WASI Sandbox

Run WebAssembly System Interface (WASI Preview 1) commands with [wazero](https://wazero.io/). Use the local CLI for development, the Docker worker for isolated Linux jobs, or the macOS MCP server to run tests from Codex.

## Download and run a release

[GitHub Releases](https://github.com/fatelei/wasm-sandbox/releases) provides prebuilt archives for macOS and Linux on amd64 and arm64. Each archive includes the local runner, the Docker launcher, and a sample WASI module.

Run the following in a terminal. You need `curl`, `tar`, a SHA-256 utility, and `jq` to read the result.

```sh
version="$(curl -fsSL https://api.github.com/repos/fatelei/wasm-sandbox/releases/latest | jq -er '.tag_name')"
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "This release supports macOS and Linux." >&2; exit 1 ;;
esac
case "$(uname -m)" in
  aarch64|arm64) arch=arm64 ;;
  x86_64) arch=amd64 ;;
  *) echo "This release supports arm64 and amd64." >&2; exit 1 ;;
esac

bundle="wasm-sandbox_${version}_${os}_${arch}"
archive="$bundle.tar.gz"
release="https://github.com/fatelei/wasm-sandbox/releases/download/$version"
curl -fLO "$release/$archive"
curl -fLO "$release/SHA256SUMS"
awk -v archive="$archive" '$2 == archive { print; found=1 } END { if (!found) exit 1 }' SHA256SUMS > "$archive.sha256"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum -c "$archive.sha256"
else
  shasum -a 256 -c "$archive.sha256"
fi
tar -xzf "$archive"

mkdir -p -m 700 "$bundle/tasks"
"./$bundle/wasm-sandbox" -workspace-parent "$bundle/tasks" \
  -workspace-backend directory "./$bundle/workspace.wasm" 'hello from the release' \
  > "$bundle/tasks/result.json"
work_dir="$(jq -er '.work_dir' "$bundle/tasks/result.json")"
cat "$work_dir/artifacts/result.txt"
```

The macOS archives also include `wasm-sandbox-mcp`. To register it using the extracted directory, run the following and then start a new Codex session.

```sh
mkdir -p -m 700 "$bundle/task-images"
codex mcp add wasi-sandbox -- "$PWD/$bundle/wasm-sandbox-mcp" \
  -module-root "$PWD/$bundle" -artifact-parent "$PWD/$bundle/task-images"
```

The Linux archives also include `wasm-sandbox-worker` and `Dockerfile.worker`. Build the worker image from the archive matching your Linux Docker daemon's architecture. You can use the Docker launcher from the archive matching your own host.

```sh
docker_arch="$(docker version --format '{{.Server.Arch}}')"
worker_bundle="wasm-sandbox_${version}_linux_${docker_arch}"
if [ "$worker_bundle" != "$bundle" ]; then
  curl -fLO "$release/$worker_bundle.tar.gz"
  awk -v archive="$worker_bundle.tar.gz" '$2 == archive { print; found=1 } END { if (!found) exit 1 }' SHA256SUMS > "$worker_bundle.tar.gz.sha256"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c "$worker_bundle.tar.gz.sha256"
  else
    shasum -a 256 -c "$worker_bundle.tar.gz.sha256"
  fi
  tar -xzf "$worker_bundle.tar.gz"
fi
docker build --network=none --platform "linux/$docker_arch" --provenance=false \
  -t wasi-worker:local -f "$worker_bundle/Dockerfile.worker" "$worker_bundle"

mkdir -p ./job-artifacts
"./$bundle/wasm-sandbox-docker" -artifacts ./job-artifacts \
  -cpu-millis 500 -memory-mib 128 -disk-mib 4 -inodes 2 -timeout 3s \
  "./$bundle/workspace.wasm" 'hello from the release worker' > ./job-artifacts/result.json
archive="$(jq -er '.artifact_archive' ./job-artifacts/result.json)"
tar -xOf "$archive" work/artifacts/result.txt
```

## Build from source

Install Go 1.25 or newer and Git. The examples use `jq` to read JSON results.

```sh
git clone https://github.com/fatelei/wasm-sandbox.git
cd wasm-sandbox
mkdir -p ./bin ./modules ./input

go build -o ./bin/wasm-sandbox ./cmd/wasm-sandbox
GOOS=wasip1 GOARCH=wasm go build -o ./modules/readfile.wasm ./examples/readfile
printf 'hello from WASI\n' > ./input/message.txt

./bin/wasm-sandbox -input ./input ./modules/readfile.wasm \
  | jq -r '.stdout_base64 | @base64d'
```

The example prints `hello from WASI`. The runner exposes `./input` at the guest path `/input` as a read-only directory. Put runner flags before the module path and guest arguments after it.

The CLI reports guest stdout and stderr as Base64 in `stdout_base64` and `stderr_base64`. It returns the guest's status in `exit_code` or a runner failure in `error`. The shell exit status is 1 on a guest failure or runner error. Use `./bin/wasm-sandbox -h` to see every flag.

## Write files to a local workspace

Continue from [Build from source](#build-from-source). This example works on Linux and macOS.

```sh
GOOS=wasip1 GOARCH=wasm go build -o ./modules/workspace.wasm ./examples/workspace
mkdir -p -m 700 ./tasks

./bin/wasm-sandbox -workspace-parent ./tasks -workspace-backend directory \
  -workspace-bytes 10485760 -workspace-inodes 1000 \
  ./modules/workspace.wasm 'hello from /work' > ./tasks/result.json

work_dir="$(jq -er '.work_dir' ./tasks/result.json)"
cat "$work_dir/artifacts/result.txt"
```

Each run gets its own writable `/work`. Set `-workspace-backend fuse` to use FUSE on Linux, with access to `/dev/fuse` and either `fusermount3` or direct mount permission. When you omit the flag, Linux uses FUSE and macOS uses a native directory. macOS also supports requesting FUSE with a compatible macFUSE installation. The macFUSE mount path still needs a test on a machine with macFUSE installed.

`-workspace-bytes` limits the total logical size of regular files, including sparse regions. `-workspace-inodes` limits files and directories under `/work`, excluding its root. Set either value to zero to disable that limit. Deleted files with open handles remain charged until the last handle closes. Quota violations return WASI `ERANGE` and set `workspace_quota_exceeded` in the result. With quotas enabled, a guest can open a file in append mode, while changing the append flag on an open handle returns `ENOSYS`.

Keep the workspace parent outside the input directory and give the runner exclusive control over active task directories. The guest can create regular files and directories. The filesystem rejects symbolic links and hard links. The runner detaches FUSE at the end of the run and returns the retained host path in `work_dir`, including after a guest failure or timeout. After collecting the files, clean up the corresponding `task-*` directory.

## Use a fixed-size APFS image on macOS

The APFS backend requires a macOS account that can attach and detach disk images. Choose an image size of at least 64 MiB. The APFS filesystem and partition metadata use part of that capacity.

```sh
./bin/wasm-sandbox -workspace-parent ./tasks -workspace-backend apfs \
  -workspace-image-mib 64 -workspace-inodes 1000 \
  ./modules/workspace.wasm 'hello from APFS' > ./tasks/apfs-result.json
```

The runner detaches the image after execution and returns its path in `work_image`. The caller owns the retained image. The `workspace_quota_exceeded` flag reports WASI-layer byte and inode violations. APFS enforces the image capacity separately.

Mount the image read-only to retrieve the example's output.

```sh
(
  image="$(jq -er '.work_image' ./tasks/apfs-result.json)" || exit 1
  mount_dir="$(mktemp -d)"
  hdiutil attach -readonly -nobrowse -noautoopen -mountpoint "$mount_dir" "$image" || exit 1
  trap 'hdiutil detach "$mount_dir"; if [ -d "$mount_dir" ]; then rmdir "$mount_dir"; fi' EXIT
  cat "$mount_dir/work/artifacts/result.txt"
)
```

If a task reports a detach error or the launcher is forcibly stopped, use `hdiutil info` to check for the active image before removing the task directory.

## Run jobs in Linux Docker containers

Use a Linux Docker daemon, including one provided by Docker Desktop. From the repository root, build the Linux worker for the daemon's architecture, then build the launcher for your host. The launcher uses the local image and starts a new non-root, network-disabled container with a read-only root filesystem for every job.

```sh
stage="$(mktemp -d)"
mkdir -p "$stage/image" ./job-artifacts
arch="$(docker version --format '{{.Server.Arch}}')"

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
  -o "$stage/image/wasm-sandbox-worker" ./cmd/wasm-sandbox-worker
docker build --network=none --platform "linux/$arch" --provenance=false \
  -t wasi-worker:local -f Dockerfile.worker "$stage/image"

go build -o "$stage/wasm-sandbox-docker" ./cmd/wasm-sandbox-docker
GOOS=wasip1 GOARCH=wasm go build -o "$stage/workspace.wasm" ./examples/workspace

"$stage/wasm-sandbox-docker" -artifacts ./job-artifacts \
  -cpu-millis 500 -memory-mib 128 -disk-mib 4 -inodes 2 -timeout 3s \
  "$stage/workspace.wasm" 'hello from Docker' > "$stage/result.json"

archive="$(jq -er '.artifact_archive' "$stage/result.json")"
tar -xOf "$archive" work/artifacts/result.txt
```

| Flag | What it controls |
| --- | --- |
| `-cpu-millis` | CPU quota in thousandths of a core. `500` is half a core. |
| `-memory-mib` | Container memory, with swap disabled. Guest linear memory is capped at half this value, up to 4096 MiB. |
| `-disk-mib` | Workspace tmpfs capacity and the guest's logical file-size budget. The tmpfs also counts against the container memory cap. |
| `-inodes` | Guest file and directory count. The tmpfs reserves three additional inodes for runner directories. |
| `-timeout` | Guest execution deadline. The launcher adds 15 seconds for container startup and export, then allows up to 10 seconds for cleanup. |

The launcher removes the container and its tmpfs and retains a tar archive containing `result.json` and files under `work/`. It captures files written before a guest failure or a WASI timeout. A container OOM or forced cancellation can end the job before export. The caller owns the archives and their retention policy. Use `-image` to select a trusted local worker image.

## Run tests from Codex on macOS

Build the local MCP server and register it with Codex. Reuse `./modules/workspace.wasm` from the local workspace example. The server needs permission to mount APFS images on the host.

```sh
mkdir -p ./bin ./modules
mkdir -p -m 700 ./task-images
go build -o ./bin/wasm-sandbox-mcp ./cmd/wasm-sandbox-mcp
GOOS=wasip1 GOARCH=wasm go build -o ./modules/workspace.wasm ./examples/workspace

codex mcp add wasi-sandbox -- "$PWD/bin/wasm-sandbox-mcp" \
  -module-root "$PWD/modules" -artifact-parent "$PWD/task-images"
```

Start a new Codex session and call `wasi-sandbox.run_wasi_test` with these arguments.

```json
{
  "module": "workspace.wasm",
  "apfs_mib": 64,
  "inode_limit": 2,
  "args": ["hello from Codex"]
}
```

Use a module path relative to `-module-root`. The required `apfs_mib` must be at least 64, and `inode_limit` must be positive. The server's `-max-image-mib` defaults to 1024. Set optional `timeout_ms` to override the 3000 ms execution deadline. The tool returns the retained image in `work_image` and reports detach status in `image_detached`. Use the read-only APFS mount procedure above to retrieve files.

## Embed the runner in Go

- Call [`sandbox.Run(ctx, wasm, options)`](sandbox.go) for an in-process run. It returns captured output as byte slices and reports the guest's exit code in `Result.ExitCode`.
- Call [`dockerworker.Run(ctx, config, limits, wasm, args)`](dockerworker/run.go) to launch a separate Linux container. Set an earlier deadline on the Go context to bound startup and export. Read `Result.ArtifactArchive` for the host archive path.

By default, the in-process runner creates a fresh Wasm runtime with an empty stdin, no preopened directories, and no inherited environment, network, or process access. The default guest limits are 3 seconds, 64 MiB of linear memory, and 1 MiB per output stream. The module size limit is 16 MiB. Give `-input` only the files the task may read. Blocking host I/O can outlast the Wasm execution deadline. For untrusted multi-tenant jobs, place the runner in an outer worker with operating-system resource limits.

## Run the tests

GitHub Actions runs the Go checks and Linux Docker integration suite on pushes and pull requests. Run the same checks locally from the repository root.

```sh
go test ./...
go vet ./...
./scripts/test-docker-worker.sh
```

The Docker tests cover configured CPU and memory limits, container OOM, disk and inode exhaustion, timeout cleanup, and artifact contents. To test a local workspace backend directly, build `./modules/workspace.wasm` first and run the command for your platform.

```sh
# Linux with working FUSE mounts
WASM_FUSE_TEST_MODULE="$PWD/modules/workspace.wasm" go test -run '^TestFUSEWorkspace$' -v

# macOS with permission to attach APFS images
WASM_APFS_TEST_MODULE="$PWD/modules/workspace.wasm" go test -run '^TestAPFSWorkspace$' -v
```

## Publish a release

Push a new version tag from the commit you want to release.

```sh
git tag -a v0.1.1 -m 'Release v0.1.1'
git push origin v0.1.1
```

The [Release workflow](.github/workflows/release.yml) runs the same Go and Linux Docker worker checks as CI. After they pass, it cross-compiles the macOS and Linux archives for amd64 and arm64, generates `SHA256SUMS`, and publishes the four archives and checksum file to GitHub Releases. A rerun can resume a draft release and leaves published releases alone.

To build the same packages locally without publishing, run `./scripts/build-release.sh v0.1.1 /tmp/wasm-sandbox-release`.
