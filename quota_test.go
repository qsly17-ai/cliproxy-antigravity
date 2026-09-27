package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseQuotaPayload(t *testing.T) {
	now := time.Date(2026, 9, 27, 1, 0, 0, 0, time.UTC)
	snapshot, err := parseQuotaPayload([]byte(`{"email":"user@example.com","plan_tier":"Pro","quota":{"gemini-weekly":{"remaining_fraction":0.625,"reset_time":"2026-10-01T00:00:00Z"},"disabled":{},"bad":{"remaining_fraction":1.5}}}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Buckets) != 1 || snapshot.Buckets["gemini-weekly"].RemainingFraction != 0.625 {
		t.Fatalf("quota buckets = %#v", snapshot.Buckets)
	}
	if snapshot.Email != "user@example.com" || !snapshot.FetchedAt.Equal(now) {
		t.Fatalf("quota metadata = %#v", snapshot)
	}
}

func TestQuotaCaptureRestoresExistingStatusLine(t *testing.T) {
	p := &accountPool{root: t.TempDir()}
	home, _ := p.accountPaths("test")
	settingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0700); err != nil {
		t.Fatal(err)
	}
	before := []byte(`{"colorScheme":"dark","statusLine":{"type":"command","command":"old-status"}}`)
	if err := os.WriteFile(settingsPath, before, 0600); err != nil {
		t.Fatal(err)
	}
	_, restore, err := installQuotaCapture(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var status struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(got["statusLine"], &status); err != nil {
		t.Fatal(err)
	}
	if status.Command != "old-status" || string(got["colorScheme"]) != `"dark"` {
		t.Fatalf("settings were not restored: %s", raw)
	}
}

func TestParseQuotaPayloadRejectsUnknown(t *testing.T) {
	if _, err := parseQuotaPayload([]byte(`{"quota":{}}`), time.Now()); err == nil {
		t.Fatal("empty quota should remain unknown")
	}
}

func TestFetchPoolQuotaUsesCachedAccountBuckets(t *testing.T) {
	cfg := defaultConfig()
	cfg.PoolRoot = t.TempDir()
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	setConfig(cfg)
	p := currentPool()
	if err := p.addAccount("one", "Account One"); err != nil {
		t.Fatal(err)
	}
	_, path, _, _ := quotaPaths(p, "one")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"fetched_at":"2026-09-27T00:00:00Z","buckets":{"weekly":{"remaining_fraction":0.4,"reset_time":"2026-10-01T00:00:00Z"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := fetchPoolQuota()
	if len(got.Groups) != 1 || got.Groups[0].DisplayName != "Account One" || got.Groups[0].Buckets[0].RemainingFraction != 0.4 {
		t.Fatalf("normalized quota = %#v", got)
	}
}
