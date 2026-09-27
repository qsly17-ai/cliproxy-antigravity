package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUniversalPromptOverride(t *testing.T) {
	old := currentConfig()
	t.Cleanup(func() { setConfig(old) })
	root := t.TempDir()
	promptFile := filepath.Join(root, "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("RP_REPLACEMENT"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.HomeDir = root
	cfg.SystemPromptFile = promptFile
	setConfig(cfg)
	if err := configurePool(cfg); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"messages":[{"role":"system","content":"CLIENT_SYSTEM"},{"role":"developer","content":"CLIENT_DEVELOPER"},{"role":"user","content":"hello"}]}`)
	for _, tc := range []struct {
		name, model, original string
		code                  bool
	}{
		{"RP chat", "agy/gemini-3.8-flash-high", string(payload), false},
		{"RP responses", "agy/gemini-3.8-flash-low", `{"input":"hello"}`, false},
		{"RP future Gemini", "agy/gemini-future-pro:high", ``, false},
		{"covered Gemini chat", "gemini-3.8-flash-high", string(payload), false},
		{"covered Gemini responses", "gemini-3.8-flash", `{"input":"hello"}`, false},
		{"covered Claude prefixed", "agy/claude-3-7-sonnet-thought", string(payload), false},
		{"covered default", "agy/default", `{"input":"hello"}`, false},
		{"empty model", "", ``, false},
		{"non-Gemini prefix", "agy/not-gemini", ``, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := prepareExecution(rpcExecutorRequest{Model: tc.model, SourceFormat: "openai", OriginalRequest: []byte(tc.original), Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			defer e.release()
			for _, marker := range []string{"CLIENT_SYSTEM", "CLIENT_DEVELOPER"} {
				if strings.Contains(e.prompt, marker) != tc.code {
					t.Fatalf("wrong prompt mode: %s", e.prompt)
				}
			}
			if (e.cfg.AgentPath == "") != tc.code {
				t.Fatalf("wrong agent: %s", e.cfg.AgentPath)
			}
			if !tc.code {
				raw, err := os.ReadFile(filepath.Join(root, ".gemini", "config", "agents", e.cfg.AgentPath+".md"))
				if err != nil || !strings.Contains(string(raw), "excludeDefaultComponents: true") || !strings.Contains(string(raw), "RP_REPLACEMENT") {
					t.Fatalf("replacement agent: %s, %v", raw, err)
				}
			}
		})
	}
	// All models must report a broken override file rather than silently bypass it.
	cfg.SystemPromptFile = root
	setConfig(cfg)
	if _, err := prepareExecution(rpcExecutorRequest{Model: "agy/claude-3-7-sonnet-thought", Payload: payload}); err == nil {
		t.Fatal("must report unreadable override")
	}
}
