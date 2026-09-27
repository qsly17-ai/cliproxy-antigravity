package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeAuthParsingAndSelection(t *testing.T) {
	cfg := defaultConfig()
	cfg.PoolRoot = t.TempDir()
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	setConfig(cfg)
	p := currentPool()
	for _, id := range []string{"first", "second"} {
		payload, _ := json.Marshal(map[string]any{
			"type": providerID, "agy_account_id": id, "max_concurrent": 2,
			"agy_token": map[string]string{"access_token": "test-only"},
		})
		auth, handled, err := parseNativeAuth(nativeAuthRequest{FileName: "agy-" + id + ".json", RawJSON: payload})
		if err != nil || !handled {
			t.Fatalf("parse %s: handled=%v err=%v", id, handled, err)
		}
		if auth.Metadata["agy_token"] != nil {
			t.Fatal("credential leaked into public metadata")
		}
		if !accountAuthenticated(p, id) {
			t.Fatalf("%s token not restored", id)
		}
	}
	cfg, id, release, err := p.selectNativeAccount(rpcExecutorRequest{
		AuthID: "agy-second.json", AuthMetadata: map[string]any{"agy_account_id": "second", "max_concurrent": 2},
	}, "")
	if err != nil || id != "second" || !strings.Contains(cfg.HomeDir, "second") {
		t.Fatalf("selection: id=%s err=%v", id, err)
	}
	release()
	if _, _, _, err := p.selectNativeAccount(rpcExecutorRequest{}, ""); err == nil {
		t.Fatal("missing CPA auth was accepted")
	}
}

func TestNativePromptAgentReplacesRequestOverride(t *testing.T) {
	cfg := defaultConfig()
	cfg.HomeDir = t.TempDir()
	name, err := installPromptAgent(cfg, "Reply with exactly CPA_NATIVE_OVERRIDE_OK.")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.HomeDir, ".gemini", "config", "agents", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "excludeDefaultComponents: true") || !strings.Contains(string(raw), "tools: []") {
		t.Fatal("agent does not replace built-in prompt components")
	}
	request := []byte(`{"messages":[{"role":"system","content":"OLD_SYSTEM"},{"role":"user","content":"Hello"}]}`)
	prompt, err := buildPromptWithAgent(request, "", "", "Reply with exactly CPA_NATIVE_OVERRIDE_OK.")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "OLD_SYSTEM") || strings.Contains(prompt, "CPA_NATIVE_OVERRIDE_OK") || !strings.Contains(prompt, "Hello") {
		t.Fatalf("forwarded prompt contains duplicate or old instructions: %s", prompt)
	}
}

func TestNativeLoginStartsAndCancelsWithRealCLI(t *testing.T) {
	binary := os.Getenv("AGY_TEST_BINARY")
	if binary == "" {
		t.Skip("AGY_TEST_BINARY is required for CLI integration")
	}
	cfg := defaultConfig()
	cfg.BinaryPath = binary
	cfg.PoolRoot = t.TempDir()
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	setConfig(cfg)
	authDir := t.TempDir()
	raw, err := startNativeLogin(nativeAuthRequest{Host: nativeHost{AuthDir: authDir}})
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct{ Result struct{ URL, State string } }
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	defer cancelNativeLogin(envelope.Result.State)
	link, err := url.Parse(envelope.Result.URL)
	if err != nil || link.Hostname() != "accounts.google.com" || link.Query().Get("code_challenge") == "" || link.Query().Get("state") == "" {
		t.Fatalf("incomplete Google OAuth URL: parse error %v, length %d, host %q, challenge %t, state %t", err, len(envelope.Result.URL), link.Hostname(), link.Query().Get("code_challenge") != "", link.Query().Get("state") != "")
	}
	if !validNativeState(envelope.Result.State) {
		t.Fatal("invalid CPA OAuth state")
	}
	cancelNativeLogin(envelope.Result.State)
	nativeLogins.Lock()
	_, found := nativeLogins.sessions[envelope.Result.State]
	nativeLogins.Unlock()
	if found {
		t.Fatal("cancel left an active OAuth session")
	}
}

func TestExtractOAuthHyperlink(t *testing.T) {
	raw := "\x1b]8;id=abc;https://accounts.google.com/o/oauth2/auth?code_challenge=abc&state=xyz\x1b\\"
	matches := oauthHyperlinkPattern.FindAllStringSubmatch(raw, -1)
	if len(matches) != 1 || matches[0][1] != "https://accounts.google.com/o/oauth2/auth?code_challenge=abc&state=xyz" {
		t.Fatalf("failed to extract OSC8 hyperlink: %#v", matches)
	}
}
