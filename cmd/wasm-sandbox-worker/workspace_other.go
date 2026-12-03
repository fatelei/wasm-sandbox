//go:build !linux

package main

import "errors"

func verifyWorkspace(_, _ int64) error {
	return errors.New("the Docker WASI worker requires Linux")
}
