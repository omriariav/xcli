//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || linux)

package authcmd

import (
	"bufio"
	"os"
)

func isTerminal(f *os.File) bool { return false }

func readHiddenLine(f *os.File, r *bufio.Reader) (string, error) { return "", errNoTTY }
