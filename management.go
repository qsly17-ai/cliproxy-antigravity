package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const managementPath = "/v0/management/plugins/cliproxy-antigravity"

type managementRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

type resourceRoute struct {
	Path        string `json:"path"`
	Menu        string `json:"menu"`
	Description string `json:"description"`
}

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes"`
	Resources []resourceRoute   `json:"resources"`
}

type managementRequest struct {
	Method  string      `json:"Method"`
	Path    string      `json:"Path"`
	Headers http.Header `json:"Headers"`
	Query   url.Values  `json:"Query"`
	Body    []byte      `json:"Body"`
}

type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}

func managementRegistration() managementRegistrationResponse {
	base := "/plugins/cliproxy-antigravity"
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{"GET", base + "/state"},
			{"POST", base + "/accounts"},
			{"PATCH", base + "/account"},
			{"GET", base + "/prompt"},
			{"PUT", base + "/prompt"},
			{"POST", base + "/quota/refresh"},
			{"POST", base + "/login/start"},
			{"GET", base + "/login/status"},
			{"POST", base + "/login/input"},
			{"POST", base + "/login/stop"},
			{"DELETE", base + "/oauth-session"},
		},
		Resources: []resourceRoute{},
	}
}

func jsonResponse(status int, value any) managementResponse {
	raw, err := json.Marshal(value)
	if err != nil {
		status = http.StatusInternalServerError
		raw = []byte(`{"error":"response encoding failed"}`)
	}
	return managementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
		Body:       raw,
	}
}

func managementError(err error) managementResponse {
	pe := asPluginError(err)
	return jsonResponse(pe.HTTPStatus, map[string]string{"error": pe.Message, "code": pe.Code})
}

func decodeManagementBody(raw []byte, target any) error {
	if len(raw) > maxSystemPromptBytes+1024 {
		return pError("invalid_request", "request body is too large", 413)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return pError("invalid_request", "invalid JSON request body", 400)
	}
	return nil
}

func handleManagement(req managementRequest) managementResponse {
	if req.Path == "/v0/resource/plugins/cliproxy-antigravity/panel" && req.Method == http.MethodGet {
		return managementResponse{
			StatusCode: http.StatusOK,
			Headers: http.Header{
				"Content-Type":            []string{"text/html; charset=utf-8"},
				"Cache-Control":           []string{"no-store"},
				"Content-Security-Policy": []string{"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'"},
			},
			Body: panelHTML,
		}
	}
	if !strings.HasPrefix(req.Path, managementPath+"/") {
		return jsonResponse(http.StatusNotFound, map[string]string{"error": "route not found"})
	}
	p := currentPool()
	if p == nil {
		return jsonResponse(http.StatusConflict, map[string]string{"error": "pool_root is not configured"})
	}
	suffix := strings.TrimPrefix(req.Path, managementPath)
	switch req.Method + " " + suffix {
	case "DELETE /oauth-session":
		cancelNativeLogin(req.Query.Get("state"))
		return jsonResponse(http.StatusOK, map[string]any{"status": "ok"})
	case "GET /state":
		accounts := p.snapshot()
		for _, account := range accounts {
			account["quota"] = quotaForAccount(p, account["id"].(string))
		}
		return jsonResponse(http.StatusOK, map[string]any{"accounts": accounts, "max_parallel": p.maxParallel})
	case "POST /accounts":
		var body struct{ ID, Label string }
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		if err := p.addAccount(body.ID, body.Label); err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusCreated, map[string]string{"status": "created"})
	case "PATCH /account":
		var body struct {
			ID            string `json:"id"`
			Label         string `json:"label"`
			Enabled       *bool  `json:"enabled"`
			MaxConcurrent int    `json:"max_concurrent"`
		}
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		if err := p.updateAccount(body.ID, strings.TrimSpace(body.Label), body.Enabled, body.MaxConcurrent); err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusOK, map[string]string{"status": "updated"})
	case "GET /prompt":
		prompt, err := loadSystemPrompt(currentConfig())
		if err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusOK, map[string]any{"prompt": prompt, "limit": maxSystemPromptBytes,
			"cli_builtin_prompt_remains": false})
	case "PUT /prompt":
		var body struct {
			Prompt string `json:"prompt"`
		}
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		if len(body.Prompt) > maxSystemPromptBytes {
			return jsonResponse(http.StatusBadRequest, map[string]string{"error": "prompt exceeds 64 KiB"})
		}
		if err := writePrivateFile(currentConfig().SystemPromptFile, []byte(strings.TrimSpace(body.Prompt)+"\n")); err != nil {
			return managementError(err)
		}
		if err := p.syncPrompt(strings.TrimSpace(body.Prompt)); err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusOK, map[string]string{"status": "saved"})
	case "POST /quota/refresh":
		var body struct {
			ID string `json:"id"`
		}
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		if err := startQuotaRefresh(p, body.ID); err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusAccepted, map[string]string{"status": "refreshing"})
	case "POST /login/start":
		var body struct {
			ID string `json:"id"`
		}
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		session, err := startLogin(p, body.ID, currentConfig())
		if err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusAccepted, map[string]string{"session": session})
	case "GET /login/status":
		return jsonResponse(http.StatusOK, loginStatus(req.Query.Get("session")))
	case "POST /login/input":
		var body struct{ Session, Input string }
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		if err := sendLoginInput(body.Session, body.Input); err != nil {
			return managementError(err)
		}
		return jsonResponse(http.StatusOK, map[string]string{"status": "submitted"})
	case "POST /login/stop":
		var body struct{ Session string }
		if err := decodeManagementBody(req.Body, &body); err != nil {
			return managementError(err)
		}
		stopLogin(body.Session)
		return jsonResponse(http.StatusOK, map[string]string{"status": "stopped"})
	default:
		return jsonResponse(http.StatusNotFound, map[string]string{"error": "route not found"})
	}
}

func accountExists(p *accountPool, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.ID == id {
			return true
		}
	}
	return false
}

func accountAuthenticated(p *accountPool, id string) bool {
	home, _ := p.accountPaths(id)
	_, err := os.Stat(home + string(os.PathSeparator) + ".gemini" + string(os.PathSeparator) + "antigravity-cli" + string(os.PathSeparator) + "antigravity-oauth-token")
	return err == nil
}
