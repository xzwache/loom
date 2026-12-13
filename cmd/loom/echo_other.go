//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package main

import (
	"errors"
	"os"
)

func isTerminal(*os.File) bool { return false }

func hideInput(*os.File) (show func() error, err error) {
	return nil, errors.New("not supported on this system")
}
