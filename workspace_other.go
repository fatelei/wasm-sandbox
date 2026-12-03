//go:build !linux && !darwin

package sandbox

import "errors"

const fuseWorkspaceSupported = false

func mountWorkspace(_, _ string) (func() error, error) {
	return nil, errors.ErrUnsupported
}
