# Go WASI Sandbox

用纯 Go 的 wazero 执行 WASI Preview 1 命令。提供可嵌入的 `sandbox.Run` 与返回 JSON 的 CLI。需要 Go 1.25 或更新版本。

## 运行示例

```sh
go build -o ./wasm-sandbox ./cmd/wasm-sandbox
GOOS=wasip1 GOARCH=wasm go build -o ./readfile.wasm ./examples/readfile
mkdir -p ./input
printf 'hello from WASI\n' > ./input/message.txt
./wasm-sandbox -input ./input ./readfile.wasm
```

成功时返回 `{"stdout_base64":"aGVsbG8gZnJvbSBXQVNJCg==","stderr_base64":"","exit_code":0}`。CLI 用 Base64 保留任意字节，避免直接将 guest 输出写进终端。Go API 直接返回两个字节切片。Guest 的非零退出码保留在 `exit_code`，超时或 trap 则返回 `error`。这两种情况的 CLI 退出状态均为 1。CLI 标志写在模块路径前，模块路径后的参数传给 guest。

## Linux 和 macOS 可写工作区

Linux 默认使用 FUSE，需要可访问的 `/dev/fuse` 和 `fusermount3` 或直接挂载权限。macOS 默认使用原生目录，无需安装扩展。若已安装兼容的 macFUSE 挂载后端，可以显式尝试 `-workspace-backend fuse`。已在本机验证原生目录模式，原生 macFUSE 挂载仍需在安装了 macFUSE 的机器上验证。工作区父目录应由 runner 独占管理，并放在 `-input` 指定目录之外。

```sh
go build -o ./wasm-sandbox ./cmd/wasm-sandbox
GOOS=wasip1 GOARCH=wasm go build -o ./workspace.wasm ./examples/workspace
mkdir -p -m 700 ./tasks
./wasm-sandbox -workspace-parent ./tasks \
  -workspace-bytes 10485760 -workspace-inodes 1000 \
  ./workspace.wasm 'one task'
```

`-workspace-parent`（Go API 中为 `Options.WorkspaceParent`）让每次调用在父目录下创建独立的 `task-*/files`，作为 guest 的 `/work`。Guest 可以创建、读取、修改、重命名和删除普通文件与目录。符号链接和硬链接操作会被拒绝。宿主应在任务运行期间独占这些目录，避免从外部修改其内容。

任务结束后，runner 先关闭 guest，在 FUSE 模式下随后卸载文件系统。JSON 的 `work_dir`（Go API 中为 `Result.WorkDir`）指向保留的宿主目录，即使 guest 失败或超时也可读取已写入的文件。本例产物位于该目录内的 `artifacts/result.txt`。调度器读取或归档产物后，负责删除整个 `task-*` 目录。若响应报告卸载失败，应先处理残留挂载，再删除目录。

`-workspace-bytes`（`Options.WorkspaceBytes`）限制普通文件的逻辑大小总和，包括稀疏文件的空洞。`-workspace-inodes`（`Options.WorkspaceInodes`）限制文件和目录的总数，工作区根目录除外。两项默认均为 0，分别表示不限。已删除但仍有打开句柄的文件会占用配额，直至最后一个句柄关闭。超限操作会收到 WASI `ERANGE`，JSON 响应会附带 `workspace_quota_exceeded: true`，即使 guest 处理了该错误并继续运行。配置了配额的文件支持以追加模式打开，打开后更改追加标志返回 `ENOSYS`。

Linux 上可以运行实际挂载测试。以下命令会校验 FUSE 文件系统类型、并发任务的隔离与独立配额，以及成功和超时后的卸载。

```sh
WASM_FUSE_TEST_MODULE="$PWD/workspace.wasm" go test -run '^TestFUSEWorkspace$' -v
```

## macOS 固定容量 APFS 镜像

```sh
mkdir -p -m 700 ./tasks
./wasm-sandbox -workspace-parent ./tasks -workspace-backend apfs \
  -workspace-image-mib 64 -workspace-inodes 1000 \
  ./workspace.wasm 'one task'
```

Go API 使用 `WorkspaceBackend: "apfs"`、`WorkspaceImageMiB: 64` 和 `WorkspaceInodes: 1000`。每次运行创建独立的固定容量、区分大小写的 APFS 镜像，容量至少为 64 MiB。镜像大小包含 APFS 和分区元数据，guest 实际可用容量略小。可以另外设置 `WorkspaceBytes` 限制 guest 文件的逻辑大小。APFS 写满时由文件系统阻止写入，`workspace_quota_exceeded` 用于报告 WASI 层拒绝的逻辑字节或 inode 操作。

成功、guest 失败或超时后会先关闭 guest，再卸载镜像。CLI 的 `work_image`（Go API 的 `Result.WorkImage`）返回保留的 `workspace.dmg` 路径。产物位于镜像内的 `work/`，因此同一份数据只保留在镜像中。镜像卸载后仍占磁盘空间，调度器在归档或取走产物后负责清理任务目录。若进程被强制终止或返回卸载错误，可用 `hdiutil info` 检查残留挂载。

拿到响应中的镜像路径后，可以只读挂载查看产物。

```sh
mount_dir="$(mktemp -d)"
hdiutil attach -readonly -nobrowse -noautoopen -mountpoint "$mount_dir" "$image"
cat "$mount_dir/work/artifacts/result.txt"
hdiutil detach "$mount_dir"
rmdir "$mount_dir"
```

在 macOS 上可用 Codex 构建并运行下面的集成测试。镜像挂载需要宿主允许 Codex 运行 DiskImages 工具，受限会话可能需要单独授权。该 runner 可以测试编译为 WASI Preview 1 的工具，Codex 自身的终端命令仍受 Codex 的进程沙箱约束。

```sh
GOOS=wasip1 GOARCH=wasm go build -o ./workspace.wasm ./examples/workspace
WASM_APFS_TEST_MODULE="$PWD/workspace.wasm" go test -run '^TestAPFSWorkspace$' -v
```

## 在 Codex 中直接运行 WASI 测试

macOS 上的本地 MCP 服务 `wasi-sandbox` 提供 `run_wasi_test` 工具。每次调用都要提供模块文件名、APFS 容量和 inode 上限。模块路径相对于服务器配置的 `modules/` 目录，产物保存在 `task-images/`。例如，用已经编译好的 `workspace.wasm` 测试写入。

```json
{"module":"workspace.wasm","apfs_mib":64,"inode_limit":2,"args":["hello"]}
```

可选的 `timeout_ms` 默认是 3000。返回值包含 `exit_code`、Base64 编码的标准输出和标准错误，以及保留镜像的 `work_image`。已有镜像时，`image_detached` 报告是否已确认卸载。guest 测试失败或超时后仍会返回可用的镜像路径。每个任务在产物目录下有独立的子目录。

在其他 Mac 上，可以从本目录构建并注册相同的服务。启动 Codex 新会话加载配置。如桌面客户端仍显示旧工具列表，在 MCP 设置中重启后可用 `/mcp` 查看。运行 Codex 的宿主账户需要有权限挂载 APFS 镜像。

```sh
mkdir -p ./bin ./modules
mkdir -p -m 700 ./task-images
go build -o ./bin/wasm-sandbox-mcp ./cmd/wasm-sandbox-mcp
GOOS=wasip1 GOARCH=wasm go build -o ./modules/workspace.wasm ./examples/workspace
codex mcp add wasi-sandbox -- "$PWD/bin/wasm-sandbox-mcp" \
  -module-root "$PWD/modules" -artifact-parent "$PWD/task-images"
```

`-max-image-mib` 可配置服务允许的单次镜像容量上限，默认 1024 MiB。镜像至少 64 MiB，inode 上限必须为正数。产物镜像按任务保留，取走产物后可清理对应的任务目录。

## Linux 服务端 Docker worker

服务端可以调用 Go 包 `dockerworker.Run`，也可以用 `wasm-sandbox-docker` CLI。每次调用启动一个无网络、非 root、只读根文件系统的独立容器。Docker socket 只由启动器访问，worker 通过 stdin 接收 Wasm，通过 stdout 返回 tar 归档。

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
  "$stage/workspace.wasm" 'docker worker'
```

| 参数 | 生效位置 |
| --- | --- |
| `-cpu-millis` | Docker CPU cgroup。500 表示半个 CPU 的计算配额。 |
| `-memory-mib` | Docker 内存 cgroup。Docker 的内存加 swap 上限设为相同值，guest 线性内存上限为容器内存的一半，至多 4096 MiB。 |
| `-disk-mib` | 内核 tmpfs 的数据块上限，同时限制 WASI 文件的逻辑大小。tmpfs 占用会计入容器内存额度。 |
| `-inodes` | 每个 guest 的文件和目录上限。tmpfs 额外预留三个 runner 目录的 inode。 |
| `-timeout` | WASI 任务超时。启动器另给 Docker 启动及导出最多 15 秒余量，清理最多再尝试 10 秒。服务端可传入更早到期的 Go context 设置外层截止时间。 |

JSON 中的 `artifact_archive` 指向宿主机上保留的 tar 文件。归档包含 `result.json` 和 `work/` 下的文件，例如 `work/artifacts/result.txt`。guest 返回非零退出码或由 WASI 超时中断时，已写入的文件也会归档。内核 OOM 或外层强制取消可能在归档完成前终止 worker。容器及 tmpfs 会在调用收尾时删除，宿主归档由调用方归档或清理。服务端应通过受信任的本地镜像调用启动器，并对累计归档容量单独设置保留策略。

每次 push 和 pull request 都会运行 `go test ./...`、`go vet ./...` 和真实 Linux Docker 集成测试。在宿主机有 Linux Docker daemon 时，可以从仓库根目录运行同一个测试脚本。

```sh
./scripts/test-docker-worker.sh
```

## 权限与限额

- 每次调用创建独立的 runtime，默认没有文件挂载、宿主环境变量、网络或子进程接口。stdin 默认返回 EOF。
- `-input` 将调用者指定的目录通过 Go 的 `os.Root` 暴露为只读 `/input`。应提供只包含本任务授权数据的目录或挂载，尤其要管控目录中的特殊文件、硬链接和子挂载。
- 默认限额为 3 秒执行 deadline、64 MiB guest 线性内存、stdout 和 stderr 各 1 MiB，模块二进制最多 16 MiB。输出超限会取消本次运行，已接收的字节仍会返回。
- 配额在 WASI 文件系统接口执行，覆盖 guest 对 `/work` 的写入。宿主直接写入和文件系统元数据由底层文件系统管理。如需限制实际分配的磁盘块，应给工作区所在卷额外设置物理存储上限。
- 执行 deadline 用于中断正在运行的 Wasm。阻塞的宿主文件 I/O（包括 FUSE）可能超过 deadline。线性内存上限只覆盖 guest 线性内存。运行第三方模块的多租户服务还应把 runner 放进有进程级资源上限和外部超时的隔离环境。

```sh
go test ./...
go vet ./...
```
