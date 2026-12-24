//go:build !windows

package server

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

type ollamaServeProcess struct {
	pid int
	exe string
}

func listOllamaServeProcesses() []ollamaServeProcess {
	out, err := exec.Command("pgrep", "-x", "ollama").Output()
	if err != nil {
		return nil
	}
	var processes []ollamaServeProcess
	for _, field := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			continue
		}
		argsBytes, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=").Output()
		if err != nil {
			continue
		}
		args := strings.TrimSpace(string(argsBytes))
		if args == "" {
			continue
		}
		if !isOllamaServeCommand(args) {
			continue
		}
		exe := strings.Trim(args, "\"'")
		if i := strings.IndexAny(exe, " \t"); i >= 0 {
			exe = exe[:i]
		}
		processes = append(processes, ollamaServeProcess{pid: pid, exe: exe})
	}
	return processes
}

func isOllamaServeCommand(args string) bool {
	lower := strings.ToLower(strings.TrimSpace(args))
	if strings.HasSuffix(lower, "/ollama") || strings.HasSuffix(lower, "\\ollama.exe") {
		return true
	}
	return strings.HasSuffix(lower, " serve") || strings.Contains(lower, "ollama serve") || strings.Contains(lower, "/ollama serve")
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func stopLocalOllamaProcesses(ctx context.Context) (string, []int, error) {
	processes := listOllamaServeProcesses()
	if len(processes) == 0 {
		return "", nil, nil
	}
	exe := processes[0].exe
	var pids []int
	for _, p := range processes {
		pids = append(pids, p.pid)
		_ = syscall.Kill(p.pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range pids {
			if pidAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return exe, pids, nil
		}
		select {
		case <-ctx.Done():
			return exe, pids, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	for _, pid := range pids {
		if pidAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	time.Sleep(250 * time.Millisecond)
	return exe, pids, nil
}
