//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func isTerminal(file *os.File) bool {
	_, err := unix.IoctlGetTermios(descriptor(file), getTermios)
	return err == nil
}

// hideInput stops the terminal from showing what is typed, until show is
// called.
func hideInput(file *os.File) (show func() error, err error) {
	before, err := unix.IoctlGetTermios(descriptor(file), getTermios)
	if err != nil {
		return nil, err
	}
	hidden := *before
	hidden.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(descriptor(file), setTermios, &hidden); err != nil {
		return nil, err
	}
	return func() error { return unix.IoctlSetTermios(descriptor(file), setTermios, before) }, nil
}

func descriptor(file *os.File) int {
	return int(file.Fd())
}
