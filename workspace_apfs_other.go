//go:build !darwin

package sandbox

import (
	"context"
	"errors"
)

func newAPFSWorkspace(context.Context, string, int64) (*workspace, error) {
	return nil, errors.ErrUnsupported
}
