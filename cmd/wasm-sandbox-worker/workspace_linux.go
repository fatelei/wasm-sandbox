package main

import (
	"fmt"

	"github.com/fatelei/wasm-sandbox/dockerworker"
	"golang.org/x/sys/unix"
)

func verifyWorkspace(bytes, inodes int64) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(dockerworker.WorkspaceParent, &stat); err != nil {
		return fmt.Errorf("inspect workspace tmpfs: %w", err)
	}
	if stat.Type != unix.TMPFS_MAGIC || stat.Bsize <= 0 ||
		uint64(bytes)%uint64(stat.Bsize) != 0 || stat.Blocks != uint64(bytes)/uint64(stat.Bsize) ||
		stat.Files != uint64(inodes) {
		return fmt.Errorf("workspace must be a tmpfs with %d bytes and %d inodes; got filesystem %#x, %d blocks of %d bytes, and %d inodes",
			bytes, inodes, stat.Type, stat.Blocks, stat.Bsize, stat.Files)
	}
	return nil
}
