//go:build linux || darwin

package sandbox

import (
	"errors"
	"fmt"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

const fuseWorkspaceSupported = true

func mountWorkspace(mount, backing string) (func() error, error) {
	root, err := fs.NewLoopbackRoot(backing)
	if err != nil {
		return nil, fmt.Errorf("open FUSE backing directory: %w", err)
	}
	options := workspaceMountOptions()
	server, err := fuse.NewServer(fs.NewNodeFS(root, &fs.Options{}), mount, &options)
	if err != nil {
		return nil, fmt.Errorf("mount FUSE workspace: %w", err)
	}
	go server.Serve()
	if err := server.WaitMount(); err != nil {
		return nil, errors.Join(fmt.Errorf("initialize FUSE workspace: %w", err), server.Unmount())
	}
	return server.Unmount, nil
}
