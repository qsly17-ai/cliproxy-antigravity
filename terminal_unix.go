//go:build !windows

package main

import (
	"io"
	"os/exec"

	"github.com/creack/pty"
)

func startTerminal(cmd *exec.Cmd) (io.ReadWriteCloser, error) {
	return pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 2048})
}
