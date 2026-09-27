//go:build windows

package main

import (
	"fmt"
	"io"
	"os/exec"
)

func startTerminal(*exec.Cmd) (io.ReadWriteCloser, error) {
	return nil, fmt.Errorf("interactive Antigravity login and quota refresh require a Unix PTY")
}
