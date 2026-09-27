package main

import (
	"strings"
	"testing"
)

func TestPromptOverrideRemovesClientSystemAndDeveloper(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"system","content":"OLD_SYSTEM"},{"role":"developer","content":"OLD_DEVELOPER"},{"role":"user","content":"hello"}]}`)
	prompt, err := buildPromptWithOverride(raw, "", "", "NEW_PROMPT")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "NEW_PROMPT") || !strings.Contains(prompt, "hello") {
		t.Fatalf("missing prompt content: %q", prompt)
	}
	if strings.Contains(prompt, "OLD_SYSTEM") || strings.Contains(prompt, "OLD_DEVELOPER") {
		t.Fatalf("client instructions leaked into override: %q", prompt)
	}
}
