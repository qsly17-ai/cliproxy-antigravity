package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var ansiPattern = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\))`)
var urlPattern = regexp.MustCompile(`https?://[^\s<>"']+`)
var oauthHyperlinkPattern = regexp.MustCompile(`\x1b\]8;[^;]*;(https://accounts\.google\.com/[^\x1b]+)\x1b\\`)

type loginSession struct {
	mu        sync.Mutex
	id        string
	accountID string
	state     string
	url       string
	output    string
	secrets   []string
	err       string
	startedAt time.Time
	cmd       *exec.Cmd
	terminal  io.ReadWriteCloser
	stop      chan struct{}
	stopOnce  sync.Once
}

var logins = struct {
	sync.Mutex
	sessions map[string]*loginSession
}{sessions: map[string]*loginSession{}}

func startLogin(p *accountPool, id string, cfg pluginConfig) (string, error) {
	if !accountExists(p, id) {
		return "", pError("account_not_found", "account not found", http.StatusNotFound)
	}
	if accountAuthenticated(p, id) {
		return "", pError("already_authenticated", "account is already authenticated", http.StatusConflict)
	}
	release, err := p.reserveAccount(id)
	if err != nil {
		return "", err
	}
	logins.Lock()
	for sessionID, session := range logins.sessions {
		session.mu.Lock()
		running := session.state == "running"
		stale := !running && time.Since(session.startedAt) > 10*time.Minute
		session.mu.Unlock()
		if stale {
			delete(logins.sessions, sessionID)
			continue
		}
		if running {
			logins.Unlock()
			release()
			return "", pError("login_busy", "another Antigravity login is in progress", http.StatusConflict)
		}
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		logins.Unlock()
		release()
		return "", err
	}
	sessionID := hex.EncodeToString(random[:])
	home, workdir := p.accountPaths(id)
	cmd := exec.CommandContext(context.Background(), cfg.BinaryPath)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0", "TERM=xterm-256color")
	terminal, err := startTerminal(cmd)
	if err != nil {
		logins.Unlock()
		release()
		return "", fmt.Errorf("start interactive agy: %w", err)
	}
	session := &loginSession{
		id: sessionID, accountID: id, state: "running", startedAt: time.Now(),
		cmd: cmd, terminal: terminal, stop: make(chan struct{}),
	}
	logins.sessions[sessionID] = session
	logins.Unlock()
	activeProcesses.add(cmd)
	go readLoginOutput(session)
	go watchLogin(session, p, release)
	return sessionID, nil
}

func readLoginOutput(session *loginSession) {
	buffer := make([]byte, 4096)
	var rawOutput string
	for {
		n, err := session.terminal.Read(buffer)
		if n > 0 {
			rawOutput += string(buffer[:n])
			if len(rawOutput) > 16000 {
				rawOutput = rawOutput[len(rawOutput)-16000:]
			}
			clean := sanitizeTerminal(string(buffer[:n]))
			session.mu.Lock()
			if links := oauthHyperlinkPattern.FindAllStringSubmatch(rawOutput, -1); len(links) > 0 {
				session.url = links[len(links)-1][1]
			}
			for _, secret := range session.secrets {
				clean = strings.ReplaceAll(clean, secret, "[submitted]")
			}
			session.output += clean
			for _, secret := range session.secrets {
				session.output = strings.ReplaceAll(session.output, secret, "[submitted]")
			}
			if len(session.output) > 12000 {
				session.output = session.output[len(session.output)-12000:]
			}
			if session.url == "" {
				urls := urlPattern.FindAllString(session.output, -1)
				if len(urls) > 0 {
					session.url = strings.TrimRight(urls[len(urls)-1], ").,;")
				}
			}
			session.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func selectGoogleOAuth(sessionID string) error {
	logins.Lock()
	session := logins.sessions[sessionID]
	logins.Unlock()
	if session == nil {
		return pError("login_not_found", "login session not found", http.StatusNotFound)
	}
	session.mu.Lock()
	running := session.state == "running"
	output := session.output
	session.mu.Unlock()
	if !running || !strings.Contains(output, "Select login method:") || !strings.Contains(output, "> 1. Google OAuth") {
		return pError("login_not_ready", "Google OAuth is not the selected login method", http.StatusConflict)
	}
	_, err := session.terminal.Write([]byte("\r"))
	return err
}

func sanitizeTerminal(raw string) string {
	raw = ansiPattern.ReplaceAllString(raw, "")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var out strings.Builder
	for _, r := range raw {
		if r == '\n' || r == '\t' || r >= ' ' {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func watchLogin(session *loginSession, p *accountPool, release func()) {
	done := make(chan error, 1)
	go func() { done <- session.cmd.Wait() }()
	defer func() {
		killProcessTree(session.cmd)
		session.terminal.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		activeProcesses.remove(session.cmd)
		release()
	}()
	deadline := time.NewTimer(10 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-session.stop:
			session.setState("stopped", "")
			return
		case <-deadline.C:
			session.setState("error", "login timed out after 10 minutes")
			return
		case err := <-done:
			if accountAuthenticated(p, session.accountID) {
				session.setState("authenticated", "")
			} else {
				session.setState("error", fmt.Sprintf("agy exited before login completed: %v", err))
			}
			return
		case <-tick.C:
			if accountAuthenticated(p, session.accountID) {
				session.setState("authenticated", "")
				return
			}
		}
	}
}

func (session *loginSession) setState(state, errText string) {
	session.mu.Lock()
	session.state = state
	session.err = errText
	session.mu.Unlock()
}

func loginStatus(sessionID string) map[string]any {
	logins.Lock()
	session := logins.sessions[sessionID]
	logins.Unlock()
	if session == nil {
		return map[string]any{"state": "not_found"}
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return map[string]any{
		"session": session.id, "account_id": session.accountID,
		"state": session.state, "url": session.url, "output": session.output,
		"error": session.err, "started_at": session.startedAt,
	}
}

func sendLoginInput(sessionID, input string) error {
	logins.Lock()
	session := logins.sessions[sessionID]
	logins.Unlock()
	if session == nil {
		return pError("login_not_found", "login session not found", http.StatusNotFound)
	}
	input = strings.TrimSpace(input)
	if input == "" || len(input) > 4096 || strings.ContainsAny(input, "\r\n\x00") {
		return pError("invalid_login_input", "invalid login input", http.StatusBadRequest)
	}
	session.mu.Lock()
	running := session.state == "running"
	session.mu.Unlock()
	if !running {
		return pError("login_not_running", "login session is no longer running", http.StatusConflict)
	}
	session.mu.Lock()
	session.secrets = append(session.secrets, input)
	session.output = strings.ReplaceAll(session.output, input, "[submitted]")
	session.mu.Unlock()
	_, err := session.terminal.Write([]byte(input + "\r"))
	return err
}

func stopLogin(sessionID string) {
	logins.Lock()
	session := logins.sessions[sessionID]
	logins.Unlock()
	if session != nil {
		session.stopOnce.Do(func() { close(session.stop) })
	}
}

func stopAllLogins() {
	logins.Lock()
	defer logins.Unlock()
	for _, session := range logins.sessions {
		session.stopOnce.Do(func() { close(session.stop) })
	}
}
