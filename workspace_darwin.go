package sandbox

import "github.com/hanwen/go-fuse/v2/fuse"

func workspaceMountOptions() fuse.MountOptions {
	return fuse.MountOptions{
		Name:    "wasm-workspace",
		Options: []string{"noexec", "nodev", "nosuid"},
	}
}
