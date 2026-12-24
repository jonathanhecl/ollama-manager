package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gense/ollama-manager/internal/ollama"
)

type ollamaRestartResult struct {
	OK       bool   `json:"ok"`
	PID      int    `json:"pid,omitempty"`
	WaitedMS int64  `json:"waited_ms,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	OldPIDs  []int  `json:"old_pids,omitempty"`
}

func isLocalOllamaURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handleRestartOllama(w http.ResponseWriter, r *http.Request) {
	baseURL := "http://localhost:11434"
	if s != nil && s.cfg != nil && strings.TrimSpace(s.cfg.OllamaURL) != "" {
		baseURL = strings.TrimSpace(s.cfg.OllamaURL)
	}
	if !isLocalOllamaURL(baseURL) {
		writeError(w, http.StatusBadRequest, errors.New("restarting Ollama is only supported for a local instance"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	restart := s.restartOllama
	if restart == nil {
		logPath := ""
		if s.cfg != nil && strings.TrimSpace(s.cfg.Path()) != "" {
			logPath = filepath.Join(filepath.Dir(s.cfg.Path()), "ollama-restart.log")
		}
		restart = func(ctx context.Context) (ollamaRestartResult, error) {
			return restartLocalOllama(ctx, baseURL, s.ollama, logPath)
		}
	}
	res, err := restart(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	res.OK = true
	writeJSON(w, http.StatusOK, res)
}

func restartLocalOllama(ctx context.Context, baseURL string, client *ollama.Client, logPath string) (ollamaRestartResult, error) {
	start := time.Now()
	oldExe, oldPIDs, err := stopLocalOllamaProcesses(ctx)
	if err != nil {
		return ollamaRestartResult{}, fmt.Errorf("stop Ollama: %w", err)
	}
	exe := strings.TrimSpace(oldExe)
	if exe == "" || !isExecutableFile(exe) {
		found, lookErr := exec.LookPath("ollama")
		if lookErr != nil {
			return ollamaRestartResult{}, fmt.Errorf("could not find the ollama executable to restart it: %w", lookErr)
		}
		exe = found
	}
	cmd := exec.Command(exe, "serve")
	cmd.SysProcAttr = detachedSysProcAttr()
	cmd.Env = os.Environ()
	if host := ollamaHostEnv(baseURL); host != "" {
		cmd.Env = append(cmd.Env, "OLLAMA_HOST="+host)
	}
	var logFile *os.File
	if strings.TrimSpace(logPath) != "" {
		if f, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
			logFile = f
			cmd.Stdout = f
			cmd.Stderr = f
		}
	}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return ollamaRestartResult{}, fmt.Errorf("start Ollama: %w", err)
	}
	pid := cmd.Process.Pid
	if logFile != nil {
		_ = logFile.Close()
	}
	go func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for {
		if checkErr := ollamaRestartHealthy(ctx, baseURL, client); checkErr == nil {
			return ollamaRestartResult{
				OK:       true,
				PID:      pid,
				WaitedMS: time.Since(start).Milliseconds(),
				Strategy: "restart",
				OldPIDs:  oldPIDs,
			}, nil
		} else {
			lastErr = checkErr
		}
		if time.Now().After(deadline) {
			return ollamaRestartResult{}, fmt.Errorf("Ollama did not become healthy within 90s: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return ollamaRestartResult{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func ollamaRestartHealthy(ctx context.Context, baseURL string, client *ollama.Client) error {
	if client != nil {
		_, err := client.Version(ctx)
		return err
	}
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/api/version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	hc := &http.Client{Timeout: 2 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ollama /api/version returned %s", resp.Status)
	}
	return nil
}

func ollamaHostEnv(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	port := u.Port()
	if (host == "localhost" || host == "127.0.0.1" || host == "::1") && (port == "" || port == "11434") {
		return ""
	}
	return u.Host
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}
