package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAccountPoolRotationAndConversationAffinity(t *testing.T) {
	root := t.TempDir()
	cfg := defaultConfig()
	cfg.PoolRoot = root
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	setConfig(cfg)
	p := currentPool()
	for _, id := range []string{"first", "second"} {
		if err := p.addAccount(id, id); err != nil {
			t.Fatal(err)
		}
		home, _ := p.accountPaths(id)
		path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test-only"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	firstCfg, first, release, err := p.selectAccount("")
	if err != nil || first != "first" || !strings.Contains(firstCfg.HomeDir, "first") {
		t.Fatalf("first selection = %s, %v", first, err)
	}
	release()
	_, second, release, err := p.selectAccount("")
	if err != nil || second != "second" {
		t.Fatalf("second selection = %s, %v", second, err)
	}
	release()
	p.recordConversation("conversation-1", first)
	_, assigned, release, err := p.selectAccount("conversation-1")
	if err != nil || assigned != first {
		t.Fatalf("conversation affinity = %s, %v", assigned, err)
	}
	release()
	p.markFailure(first, pError("agy_rate_limit", "quota reached. Resets in 2h30m", 429))
	if !p.accounts[0].CooldownUntil.After(time.Now().Add(2 * time.Hour)) {
		t.Fatal("quota cooldown did not follow reset duration")
	}
	_, next, release, err := p.selectAccount("")
	if err != nil || next != second {
		t.Fatalf("cooldown failover = %s, %v", next, err)
	}
	release()
	if _, _, _, err := p.selectAccount("conversation-1"); err == nil {
		t.Fatal("existing conversation should not silently move to a different account")
	}
}

func TestAccountPoolConcurrentLimit(t *testing.T) {
	cfg := defaultConfig()
	cfg.PoolRoot = t.TempDir()
	cfg.MaxParallel = 1
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	setConfig(cfg)
	p := currentPool()
	if err := p.addAccount("solo", "Solo"); err != nil {
		t.Fatal(err)
	}
	home, _ := p.accountPaths("solo")
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("test-only"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, release, err := p.selectAccount("")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := p.selectAccount(""); err == nil {
		t.Fatal("expected pool concurrency limit")
	}
	release()
	release()
	if p.inFlight != 0 {
		t.Fatalf("inFlight = %d after idempotent release", p.inFlight)
	}
}
