package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var accountIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
var resetDurationPattern = regexp.MustCompile(`(?i)resets? in ([0-9]+(?:h|m|s)(?:[0-9]+(?:h|m|s))*)`)

const maxAccounts = 32

type accountRecord struct {
	ID            string    `json:"id"`
	Label         string    `json:"label"`
	Enabled       bool      `json:"enabled"`
	MaxConcurrent int       `json:"max_concurrent"`
	CooldownUntil time.Time `json:"cooldown_until,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	inFlight      int
}

type poolRegistry struct {
	Accounts      []*accountRecord  `json:"accounts"`
	Conversations map[string]string `json:"conversations,omitempty"`
}

type accountPool struct {
	mu            sync.Mutex
	root          string
	accounts      []*accountRecord
	conversations map[string]string
	cursor        int
	inFlight      int
	maxParallel   int
}

var poolState = struct {
	sync.RWMutex
	value *accountPool
}{}

func currentPool() *accountPool {
	poolState.RLock()
	defer poolState.RUnlock()
	return poolState.value
}

func configurePool(cfg pluginConfig) error {
	if cfg.PoolRoot == "" {
		poolState.Lock()
		poolState.value = nil
		poolState.Unlock()
		return nil
	}
	if err := os.MkdirAll(cfg.PoolRoot, 0700); err != nil {
		return fmt.Errorf("create pool root: %w", err)
	}
	if err := os.Chmod(cfg.PoolRoot, 0700); err != nil {
		return fmt.Errorf("protect pool root: %w", err)
	}
	p := &accountPool{root: cfg.PoolRoot, maxParallel: cfg.MaxParallel, conversations: map[string]string{}}
	raw, err := os.ReadFile(p.registryPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read account registry: %w", err)
	}
	if len(raw) > 0 {
		var saved poolRegistry
		if err := json.Unmarshal(raw, &saved); err != nil {
			return fmt.Errorf("parse account registry: %w", err)
		}
		seen := map[string]bool{}
		if len(saved.Accounts) > maxAccounts {
			return fmt.Errorf("account registry exceeds %d accounts", maxAccounts)
		}
		for _, account := range saved.Accounts {
			if account == nil || !accountIDPattern.MatchString(account.ID) || seen[account.ID] {
				return fmt.Errorf("account registry contains an invalid or duplicate ID")
			}
			seen[account.ID] = true
			if account.MaxConcurrent < 1 || account.MaxConcurrent > 8 {
				account.MaxConcurrent = 1
			}
			p.accounts = append(p.accounts, account)
		}
		for conversation, id := range saved.Conversations {
			if seen[id] && len(conversation) <= 128 {
				p.conversations[conversation] = id
			}
		}
	}
	poolState.Lock()
	poolState.value = p
	poolState.Unlock()
	return nil
}

func (p *accountPool) registryPath() string { return filepath.Join(p.root, "registry.json") }

func (p *accountPool) accountPaths(id string) (home, workdir string) {
	base := filepath.Join(p.root, "accounts", id)
	return filepath.Join(base, "home"), filepath.Join(base, "workdir")
}

func (p *accountPool) saveLocked() error {
	if len(p.conversations) > 10000 {
		p.conversations = map[string]string{}
	}
	raw, err := json.MarshalIndent(poolRegistry{Accounts: p.accounts, Conversations: p.conversations}, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(p.registryPath(), raw)
}

func writePrivateFile(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".cliproxy-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func (p *accountPool) addAccount(id, label string) error {
	id = strings.TrimSpace(strings.ToLower(id))
	label = strings.TrimSpace(label)
	if !accountIDPattern.MatchString(id) || len(label) > 80 {
		return pError("invalid_account", "account ID or label is invalid", 400)
	}
	if label == "" {
		label = id
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.ID == id {
			return pError("account_exists", "account ID already exists", 409)
		}
	}
	if len(p.accounts) >= maxAccounts {
		return pError("pool_full", "account pool supports up to 32 accounts", 409)
	}
	home, workdir := p.accountPaths(id)
	for _, path := range []string{home, workdir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
		if err := os.Chmod(path, 0700); err != nil {
			return err
		}
	}
	p.accounts = append(p.accounts, &accountRecord{ID: id, Label: label, Enabled: true, MaxConcurrent: 1})
	if prompt, err := loadSystemPrompt(currentConfig()); err == nil && prompt != "" {
		if err := writePrivateFile(filepath.Join(workdir, "AGENTS.md"), []byte(prompt+"\n")); err != nil {
			return err
		}
	}
	return p.saveLocked()
}

func (p *accountPool) syncPrompt(prompt string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		_, workdir := p.accountPaths(account.ID)
		path := filepath.Join(workdir, "AGENTS.md")
		if prompt == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if err := writePrivateFile(path, []byte(prompt+"\n")); err != nil {
			return err
		}
	}
	return nil
}

func (p *accountPool) updateAccount(id, label string, enabled *bool, maxConcurrent int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.ID != id {
			continue
		}
		if label != "" {
			if len(label) > 80 {
				return pError("invalid_account", "account label is too long", 400)
			}
			account.Label = label
		}
		if enabled != nil {
			account.Enabled = *enabled
		}
		if maxConcurrent != 0 {
			if maxConcurrent < 1 || maxConcurrent > 8 {
				return pError("invalid_account", "max_concurrent must be between 1 and 8", 400)
			}
			account.MaxConcurrent = maxConcurrent
		}
		return p.saveLocked()
	}
	return pError("account_not_found", "account not found", 404)
}

func (p *accountPool) selectAccount(conversationID string) (pluginConfig, string, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg := currentConfig()
	if p.inFlight >= p.maxParallel {
		return cfg, "", nil, pError("pool_busy", "Antigravity account pool is at its concurrency limit", 503)
	}
	assigned := p.conversations[conversationID]
	now := time.Now()
	var chosen *accountRecord
	for i := 0; i < len(p.accounts); i++ {
		index := (p.cursor + i) % len(p.accounts)
		candidate := p.accounts[index]
		if assigned != "" && candidate.ID != assigned {
			continue
		}
		if !candidate.Enabled || candidate.inFlight >= candidate.MaxConcurrent || now.Before(candidate.CooldownUntil) {
			continue
		}
		home, _ := p.accountPaths(candidate.ID)
		if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")); err != nil {
			continue
		}
		chosen = candidate
		p.cursor = (index + 1) % len(p.accounts)
		break
	}
	if chosen == nil {
		return cfg, "", nil, pError("no_account_available", "No authenticated Antigravity account is currently available", 503)
	}
	chosen.inFlight++
	p.inFlight++
	cfg.HomeDir, cfg.Workdir = p.accountPaths(chosen.ID)
	var once sync.Once
	release := func() {
		once.Do(func() {
			p.mu.Lock()
			chosen.inFlight--
			p.inFlight--
			p.mu.Unlock()
		})
	}
	return cfg, chosen.ID, release, nil
}

func (p *accountPool) reserveAccount(id string) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight >= p.maxParallel {
		return nil, pError("pool_busy", "Antigravity account pool is at its concurrency limit", 503)
	}
	for _, account := range p.accounts {
		if account.ID != id {
			continue
		}
		if account.inFlight >= account.MaxConcurrent {
			return nil, pError("account_busy", "account is currently serving a request", 503)
		}
		account.inFlight++
		p.inFlight++
		var once sync.Once
		return func() {
			once.Do(func() {
				p.mu.Lock()
				account.inFlight--
				p.inFlight--
				p.mu.Unlock()
			})
		}, nil
	}
	return nil, pError("account_not_found", "account not found", 404)
}

func (p *accountPool) recordConversation(conversationID, accountID string) {
	if conversationID == "" || len(conversationID) > 128 || accountID == "" {
		return
	}
	p.mu.Lock()
	p.conversations[conversationID] = accountID
	_ = p.saveLocked()
	p.mu.Unlock()
}

func (p *accountPool) markFailure(accountID string, err error) {
	if err == nil {
		return
	}
	var pe *pluginError
	if !errors.As(err, &pe) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.ID != accountID {
			continue
		}
		account.LastError = pe.Code
		switch pe.Code {
		case "agy_rate_limit":
			wait := time.Hour
			if match := resetDurationPattern.FindStringSubmatch(pe.Message); len(match) > 1 {
				if parsed, parseErr := time.ParseDuration(match[1]); parseErr == nil && parsed > 0 {
					wait = parsed
				}
			}
			account.CooldownUntil = time.Now().Add(wait)
		case "agy_authentication_error":
			account.CooldownUntil = time.Now().Add(5 * time.Minute)
		}
		_ = p.saveLocked()
		return
	}
}

func (p *accountPool) snapshot() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, 0, len(p.accounts))
	for _, account := range p.accounts {
		home, _ := p.accountPaths(account.ID)
		_, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"))
		out = append(out, map[string]any{
			"id": account.ID, "label": account.Label, "enabled": account.Enabled,
			"max_concurrent": account.MaxConcurrent, "in_flight": account.inFlight,
			"authenticated": err == nil, "cooldown_until": account.CooldownUntil,
			"last_error": account.LastError,
		})
	}
	return out
}
