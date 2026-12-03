package sandbox

import (
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"
)

func workspaceMountOptions() fuse.MountOptions {
	return fuse.MountOptions{
		Name:             "wasm-workspace",
		Options:          []string{"default_permissions", "noexec"},
		DirectMount:      true,
		DirectMountFlags: unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC,
	}
}
