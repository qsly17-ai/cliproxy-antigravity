package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type quotaBucket struct {
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
}

type quotaSnapshot struct {
	FetchedAt time.Time              `json:"fetched_at"`
	Email     string                 `json:"email,omitempty"`
	PlanTier  string                 `json:"plan_tier,omitempty"`
	Buckets   map[string]quotaBucket `json:"buckets"`
}

type quotaRefreshStatus struct {
	Refreshing bool
	Error      string
	StartedAt  time.Time
}

var quotaRefreshState = struct {
	sync.Mutex
	active string
	status map[string]quotaRefreshStatus
}{status: map[string]quotaRefreshStatus{}}

func quotaPaths(p *accountPool, id string) (raw, safe, script, settings string) {
	home, _ := p.accountPaths(id)
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	return filepath.Join(base, "cliproxy-quota-raw.json"),
		filepath.Join(base, "cliproxy-quota.json"),
		filepath.Join(base, "cliproxy-statusline.sh"),
		filepath.Join(base, "settings.json")
}

func quotaForAccount(p *accountPool, id string) map[string]any {
	_, path, _, _ := quotaPaths(p, id)
	view := map[string]any{"status": "unknown", "buckets": map[string]quotaBucket{}}
	if raw, err := os.ReadFile(path); err == nil {
		var snapshot quotaSnapshot
		if json.Unmarshal(raw, &snapshot) == nil && !snapshot.FetchedAt.IsZero() {
			view["status"] = "ok"
			view["fetched_at"] = snapshot.FetchedAt
			view["email"] = snapshot.Email
			view["plan_tier"] = snapshot.PlanTier
			view["buckets"] = snapshot.Buckets
		}
	}
	quotaRefreshState.Lock()
	status := quotaRefreshState.status[id]
	quotaRefreshState.Unlock()
	if status.Refreshing {
		view["status"] = "refreshing"
	} else if status.Error != "" {
		view["refresh_error"] = status.Error
	}
	return view
}

func startQuotaRefresh(p *accountPool, id string) error {
	if !accountExists(p, id) {
		return pError("account_not_found", "account not found", 404)
	}
	if !accountAuthenticated(p, id) {
		return pError("account_not_authenticated", "account has not completed login", 409)
	}
	release, err := p.reserveAccount(id)
	if err != nil {
		return err
	}
	quotaRefreshState.Lock()
	if quotaRefreshState.active != "" {
		quotaRefreshState.Unlock()
		release()
		return pError("quota_refresh_busy", "a quota refresh is already running", 429)
	}
	quotaRefreshState.active = id
	quotaRefreshState.status[id] = quotaRefreshStatus{Refreshing: true, StartedAt: time.Now()}
	quotaRefreshState.Unlock()
	go func() {
		defer release()
		err := refreshQuota(p, id, currentConfig())
		quotaRefreshState.Lock()
		quotaRefreshState.active = ""
		result := quotaRefreshStatus{}
		if err != nil {
			result.Error = err.Error()
		}
		quotaRefreshState.status[id] = result
		quotaRefreshState.Unlock()
	}()
	return nil
}

func installQuotaCapture(p *accountPool, id string) (string, func() error, error) {
	rawPath, _, scriptPath, settingsPath := quotaPaths(p, id)
	script := "#!/bin/sh\numask 077\ndir=$(dirname \"$0\")\ntmp=\"$dir/cliproxy-quota-raw.json.tmp.$$\"\ncat > \"$tmp\"\nmv \"$tmp\" \"$dir/cliproxy-quota-raw.json\"\nprintf ' '\n"
	if err := writePrivateFile(scriptPath, []byte(script)); err != nil {
		return "", nil, err
	}
	if err := os.Chmod(scriptPath, 0700); err != nil {
		return "", nil, err
	}
	settings := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(settingsPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return "", nil, fmt.Errorf("parse agy settings: %w", err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	previous, hadPrevious := settings["statusLine"]
	block, _ := json.Marshal(map[string]any{"type": "command", "command": shellQuote(scriptPath), "enabled": true})
	settings["statusLine"] = block
	updated, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", nil, err
	}
	if err := writePrivateFile(settingsPath, updated); err != nil {
		return "", nil, err
	}
	return rawPath, func() error {
		latest := map[string]json.RawMessage{}
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &latest); err != nil {
			return err
		}
		var current struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(latest["statusLine"], &current); err != nil || current.Command != shellQuote(scriptPath) {
			return nil
		}
		if hadPrevious {
			latest["statusLine"] = previous
		} else {
			delete(latest, "statusLine")
		}
		restored, err := json.MarshalIndent(latest, "", "  ")
		if err != nil {
			return err
		}
		return writePrivateFile(settingsPath, restored)
	}, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func parseQuotaPayload(raw []byte, now time.Time) (quotaSnapshot, error) {
	var payload struct {
		Email    string `json:"email"`
		PlanTier string `json:"plan_tier"`
		Quota    map[string]struct {
			RemainingFraction *float64 `json:"remaining_fraction"`
			ResetTime         string   `json:"reset_time"`
			ResetInSeconds    float64  `json:"reset_in_seconds"`
		} `json:"quota"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return quotaSnapshot{}, err
	}
	if len(payload.Quota) == 0 {
		return quotaSnapshot{}, fmt.Errorf("agy status line did not provide quota buckets")
	}
	snapshot := quotaSnapshot{FetchedAt: now, Email: payload.Email, PlanTier: payload.PlanTier, Buckets: map[string]quotaBucket{}}
	for id, bucket := range payload.Quota {
		if bucket.RemainingFraction == nil || len(id) > 100 {
			continue
		}
		remaining := *bucket.RemainingFraction
		if remaining < 0 || remaining > 1 {
			continue
		}
		reset := bucket.ResetTime
		if reset == "" && bucket.ResetInSeconds > 0 {
			reset = now.Add(time.Duration(bucket.ResetInSeconds * float64(time.Second))).UTC().Format(time.RFC3339)
		}
		if reset != "" {
			if _, err := time.Parse(time.RFC3339, reset); err != nil {
				reset = ""
			}
		}
		snapshot.Buckets[id] = quotaBucket{RemainingFraction: remaining, ResetTime: reset}
	}
	if len(snapshot.Buckets) == 0 {
		return quotaSnapshot{}, fmt.Errorf("agy status line did not provide usable quota buckets")
	}
	return snapshot, nil
}

func refreshQuota(p *accountPool, id string, cfg pluginConfig) (resultErr error) {
	rawPath, restore, err := installQuotaCapture(p, id)
	if err != nil {
		return err
	}
	defer func() {
		if err := restore(); err != nil && resultErr == nil {
			resultErr = fmt.Errorf("restore agy status line: %w", err)
		}
	}()
	_ = os.Remove(rawPath)
	home, workdir := p.accountPaths(id)
	cmd := exec.CommandContext(context.Background(), cfg.BinaryPath)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "TERM=xterm-256color")
	terminal, err := startTerminal(cmd)
	if err != nil {
		return fmt.Errorf("start agy terminal: %w", err)
	}
	activeProcesses.add(cmd)
	defer func() {
		killProcessTree(cmd)
		terminal.Close()
		_ = cmd.Wait()
		activeProcesses.remove(cmd)
	}()
	go io.Copy(io.Discard, terminal)
	time.Sleep(3 * time.Second)
	_ = os.Remove(rawPath)
	_, _ = terminal.Write([]byte("/usage\r"))
	deadline := time.After(35 * time.Second)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			return fmt.Errorf("agy did not publish quota within 35 seconds")
		case <-tick.C:
			raw, readErr := os.ReadFile(rawPath)
			if readErr != nil {
				continue
			}
			snapshot, parseErr := parseQuotaPayload(raw, time.Now())
			if parseErr != nil {
				continue
			}
			_, safePath, _, _ := quotaPaths(p, id)
			data, _ := json.MarshalIndent(snapshot, "", "  ")
			if err := writePrivateFile(safePath, data); err != nil {
				return err
			}
			_ = os.Remove(rawPath)
			return nil
		}
	}
}
