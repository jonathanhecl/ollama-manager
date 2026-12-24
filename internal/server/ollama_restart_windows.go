//go:build windows

package server

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: 0x00000008}
}

func stopLocalOllamaProcesses(ctx context.Context) (string, []int, error) {
	_ = exec.Command("taskkill", "/F", "/IM", "ollama.exe").Run()
	time.Sleep(500 * time.Millisecond)
	return "", nil, nil
}
