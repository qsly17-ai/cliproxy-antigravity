package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxSystemPromptBytes = 64 * 1024

func loadSystemPrompt(cfg pluginConfig) (string, error) {
	if cfg.SystemPromptFile == "" {
		return "", nil
	}
	info, err := os.Stat(cfg.SystemPromptFile)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Size() > maxSystemPromptBytes {
		return "", fmt.Errorf("system prompt exceeds 64 KiB")
	}
	raw, err := os.ReadFile(cfg.SystemPromptFile)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// Content-addressed agent files avoid changing a prompt used by an in-flight request.
func installPromptAgent(cfg pluginConfig, prompt string) (string, error) {
	if cfg.HomeDir == "" {
		return "", fmt.Errorf("system prompt replacement requires an isolated account HOME")
	}
	digest := sha256.Sum256([]byte(prompt))
	name := fmt.Sprintf("cpa-system-%x", digest[:8])
	path := filepath.Join(cfg.HomeDir, ".gemini", "config", "agents", name+".md")
	content := "---\nname: " + name + "\ndescription: CPA managed system prompt\nexcludeDefaultComponents: true\ninheritCustomizations: false\ntools: []\n---\n" + prompt + "\n"
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := writePrivateFile(path, []byte(content)); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	return name, nil
}
