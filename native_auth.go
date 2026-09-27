package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type nativeHost struct{ AuthDir string }
type nativeAuthData struct {
	Provider, ID, FileName, Label, Prefix, ProxyURL string
	Disabled                                        bool
	StorageJSON                                     []byte
	Metadata                                        map[string]any
	Attributes                                      map[string]string
}
type nativeAuthRequest struct {
	Provider, Path, FileName, BaseURL, State, AuthID string
	RawJSON, StorageJSON                             []byte
	Metadata                                         map[string]any
	Host                                             nativeHost
}
type nativeLogin struct {
	session, account, authDir string
	submitted                 bool
	lastPoll                  time.Time
}

var nativeLogins = struct {
	sync.Mutex
	sessions map[string]*nativeLogin
}{sessions: map[string]*nativeLogin{}}

func textField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func authAccountID(authID string, metadata map[string]any) string {
	if id := textField(metadata, "agy_account_id"); accountIDPattern.MatchString(id) {
		return id
	}
	if authID == "agy-cli.json" {
		return "primary"
	}
	id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(authID), "agy-"), ".json")
	if strings.HasPrefix(filepath.Base(authID), "agy-") && accountIDPattern.MatchString(id) {
		return id
	}
	return ""
}

func nativeAccountLimit(metadata map[string]any) (int, error) {
	raw, exists := metadata["max_concurrent"]
	if !exists {
		return 1, nil
	}
	value, ok := raw.(float64)
	if n, intOK := raw.(int); intOK {
		value, ok = float64(n), true
	}
	if !ok || value < 1 || value > 8 || value != float64(int(value)) {
		return 0, pError("invalid_concurrency", "max_concurrent must be an integer between 1 and 8", 400)
	}
	return int(value), nil
}

func tokenPath(p *accountPool, id string) string {
	home, _ := p.accountPaths(id)
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

func parseNativeAuth(req nativeAuthRequest) (nativeAuthData, bool, error) {
	var metadata map[string]any
	if err := json.Unmarshal(req.RawJSON, &metadata); err != nil {
		return nativeAuthData{}, false, nil
	}
	if textField(metadata, "type") != providerID {
		return nativeAuthData{}, false, nil
	}
	p := currentPool()
	if p == nil {
		return nativeAuthData{}, true, fmt.Errorf("pool_root is required for AGY authentication")
	}
	name := req.FileName
	if name == "" {
		name = filepath.Base(req.Path)
	}
	id := authAccountID(name, metadata)
	if id == "" {
		return nativeAuthData{}, true, fmt.Errorf("AGY auth file is missing a valid agy_account_id")
	}
	limit, err := nativeAccountLimit(metadata)
	if err != nil {
		return nativeAuthData{}, true, err
	}
	label := textField(metadata, "email")
	if label == "" {
		label = textField(metadata, "label")
	}
	if label == "" {
		label = id
	}
	if !accountExists(p, id) {
		if err := p.addAccount(id, label); err != nil {
			return nativeAuthData{}, true, err
		}
	}
	disabled, _ := metadata["disabled"].(bool)
	enabled := !disabled
	if err := p.updateAccount(id, label, &enabled, limit); err != nil {
		return nativeAuthData{}, true, err
	}
	// Restore credentials on a fresh installation, without overwriting the CLI's newer token.
	if !accountAuthenticated(p, id) {
		if token, ok := metadata["agy_token"].(map[string]any); ok {
			raw, _ := json.Marshal(token)
			if err := writePrivateFile(tokenPath(p, id), raw); err != nil {
				return nativeAuthData{}, true, err
			}
		}
	}
	metadata["agy_account_id"] = id
	metadata["max_concurrent"] = limit
	publicMetadata := make(map[string]any, len(metadata))
	for key, value := range metadata {
		if key != "agy_token" {
			publicMetadata[key] = value
		}
	}
	return nativeAuthData{Provider: providerID, FileName: name, Label: label,
		Prefix: textField(metadata, "prefix"), ProxyURL: textField(metadata, "proxy_url"), Disabled: disabled,
		Metadata: publicMetadata, StorageJSON: req.RawJSON}, true, nil
}

func handleAuthMethod(method string, raw []byte) ([]byte, error) {
	var req nativeAuthRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	switch method {
	case "auth.parse":
		auth, handled, err := parseNativeAuth(req)
		if err != nil {
			return nil, err
		}
		return okEnvelope(map[string]any{"Handled": handled, "Auth": auth})
	case "auth.login.start":
		return startNativeLogin(req)
	case "auth.login.poll":
		return pollNativeLogin(req)
	case "auth.refresh":
		// The official CLI owns token refresh; export its latest token to the CPA record.
		metadata := req.Metadata
		if metadata == nil {
			_ = json.Unmarshal(req.StorageJSON, &metadata)
		}
		id := authAccountID(req.AuthID, metadata)
		auth, err := completedNativeAuth(id, filepath.Base(req.AuthID), metadata)
		if err != nil {
			return nil, err
		}
		return okEnvelope(map[string]any{"Auth": auth, "NextRefreshAfter": time.Now().Add(24 * time.Hour)})
	}
	return nil, fmt.Errorf("unsupported auth method")
}

func startNativeLogin(req nativeAuthRequest) ([]byte, error) {
	p := currentPool()
	if p == nil || req.Host.AuthDir == "" {
		return nil, fmt.Errorf("AGY pool and CPA auth directory are required")
	}
	var random [10]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(random[:])
	if err := p.addAccount(id, "Antigravity CLI"); err != nil {
		return nil, err
	}
	session, err := startLogin(p, id, currentConfig())
	if err != nil {
		removePendingAccount(p, id)
		return nil, err
	}
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	selectedGoogle := false
	for {
		select {
		case <-deadline.C:
			status := loginStatus(session)
			link, _ := status["url"].(string)
			state, _ := status["state"].(string)
			stopLogin(session)
			removePendingAccount(p, id)
			return nil, fmt.Errorf("AGY did not provide an authorization link (selected Google: %t, session: %s, link length: %d); retry login", selectedGoogle, state, len(link))
		case <-tick.C:
			status := loginStatus(session)
			if !selectedGoogle {
				if output, _ := status["output"].(string); strings.Contains(output, "Select login method:") {
					if err := selectGoogleOAuth(session); err != nil {
						stopLogin(session)
						removePendingAccount(p, id)
						return nil, err
					}
					selectedGoogle = true
				}
			}
			link, _ := status["url"].(string)
			u, parseErr := url.Parse(link)
			if parseErr != nil || u.Scheme != "https" || u.Hostname() != "accounts.google.com" || u.Query().Get("state") == "" {
				continue
			}
			state := session
			if !validNativeState(state) {
				stopLogin(session)
				removePendingAccount(p, id)
				return nil, fmt.Errorf("invalid OAuth state from AGY")
			}
			nativeLogins.Lock()
			nativeLogins.sessions[state] = &nativeLogin{session: session, account: id, authDir: req.Host.AuthDir, lastPoll: time.Now()}
			nativeLogins.Unlock()
			go expireNativeLogin(state)
			return okEnvelope(map[string]any{"Provider": providerID, "URL": link, "State": state, "ExpiresAt": time.Now().Add(10 * time.Minute)})
		}
	}
}

func validNativeState(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func pollNativeLogin(req nativeAuthRequest) ([]byte, error) {
	nativeLogins.Lock()
	s := nativeLogins.sessions[req.State]
	if s == nil {
		nativeLogins.Unlock()
		return okEnvelope(map[string]string{"Status": "error", "Message": "Login expired or cancelled; start again"})
	}
	s.lastPoll = time.Now()
	if !s.submitted {
		path := filepath.Join(s.authDir, ".oauth-agy-"+req.State+".oauth")
		if raw, err := os.ReadFile(path); err == nil {
			var callback struct{ Code, State, Error string }
			if err := json.Unmarshal(raw, &callback); err != nil || callback.State != req.State {
				nativeLogins.Unlock()
				return nil, fmt.Errorf("invalid OAuth callback")
			}
			_ = os.Remove(path)
			if callback.Error != "" {
				nativeLogins.Unlock()
				cancelNativeLogin(req.State)
				return okEnvelope(map[string]string{"Status": "error", "Message": "Google authorization was declined"})
			}
			if err := sendLoginInput(s.session, callback.Code); err != nil {
				nativeLogins.Unlock()
				return nil, err
			}
			s.submitted = true
		}
	}
	session, account := s.session, s.account
	nativeLogins.Unlock()
	status := loginStatus(session)
	switch status["state"] {
	case "authenticated":
		auth, err := completedNativeAuth(account, "agy-"+account+".json", nil)
		if err != nil {
			return nil, err
		}
		return okEnvelope(map[string]any{"Status": "success", "Auth": auth})
	case "error", "stopped", "not_found":
		return okEnvelope(map[string]string{"Status": "error", "Message": "AGY login ended; cancel and retry"})
	default:
		return okEnvelope(map[string]string{"Status": "pending"})
	}
}

func completedNativeAuth(id, name string, metadata map[string]any) (nativeAuthData, error) {
	p := currentPool()
	if p == nil || !accountIDPattern.MatchString(id) {
		return nativeAuthData{}, fmt.Errorf("invalid AGY account")
	}
	raw, err := os.ReadFile(tokenPath(p, id))
	if err != nil {
		return nativeAuthData{}, fmt.Errorf("AGY credential is unavailable")
	}
	var token map[string]any
	if json.Unmarshal(raw, &token) != nil {
		return nativeAuthData{}, fmt.Errorf("invalid AGY credential")
	}
	copyMetadata := map[string]any{}
	for k, v := range metadata {
		copyMetadata[k] = v
	}
	copyMetadata["type"], copyMetadata["agy_account_id"], copyMetadata["agy_token"] = providerID, id, token
	if _, ok := copyMetadata["max_concurrent"]; !ok {
		copyMetadata["max_concurrent"] = 1
	}
	if jwt, ok := token["id_token"].(string); ok {
		parts := strings.Split(jwt, ".")
		if len(parts) == 3 {
			if payload, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
				var claims map[string]any
				if json.Unmarshal(payload, &claims) == nil {
					if email := textField(claims, "email"); email != "" {
						copyMetadata["email"] = email
					}
				}
			}
		}
	}
	storage, _ := json.Marshal(copyMetadata)
	auth, _, err := parseNativeAuth(nativeAuthRequest{FileName: name, RawJSON: storage})
	return auth, err
}

func cancelNativeLogin(state string) {
	nativeLogins.Lock()
	s := nativeLogins.sessions[state]
	delete(nativeLogins.sessions, state)
	nativeLogins.Unlock()
	if s != nil {
		stopLogin(s.session)
		_ = os.Remove(filepath.Join(s.authDir, ".oauth-agy-"+state+".oauth"))
		removePendingAccount(currentPool(), s.account)
	}
}

func expireNativeLogin(state string) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for range tick.C {
		nativeLogins.Lock()
		s := nativeLogins.sessions[state]
		stale := s != nil && time.Since(s.lastPoll) > 45*time.Second
		nativeLogins.Unlock()
		if s == nil {
			return
		}
		if stale {
			cancelNativeLogin(state)
			return
		}
	}
}

func removePendingAccount(p *accountPool, id string) {
	if p == nil || accountAuthenticated(p, id) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, a := range p.accounts {
		if a.ID == id {
			p.accounts = append(p.accounts[:i], p.accounts[i+1:]...)
			_ = p.saveLocked()
			return
		}
	}
}

func (p *accountPool) selectNativeAccount(req rpcExecutorRequest, conversation string) (pluginConfig, string, func(), error) {
	cfg := currentConfig()
	metadata := req.AuthMetadata
	if metadata == nil {
		_ = json.Unmarshal(req.StorageJSON, &metadata)
	}
	id := authAccountID(req.AuthID, metadata)
	if id == "" {
		return cfg, "", nil, pError("auth_required", "CPA must select an AGY authentication file", 401)
	}
	limit, err := nativeAccountLimit(metadata)
	if err != nil {
		return cfg, "", nil, err
	}
	if disabled, _ := metadata["disabled"].(bool); disabled {
		return cfg, "", nil, pError("auth_disabled", "AGY authentication is disabled", 401)
	}
	p.mu.Lock()
	assigned := p.conversations[conversation]
	p.mu.Unlock()
	if assigned != "" && assigned != id {
		return cfg, "", nil, pError("conversation_account_mismatch", "Resume this conversation with its original authentication file", 409)
	}
	if !accountAuthenticated(p, id) {
		return cfg, "", nil, pError("auth_missing", "AGY account needs OAuth login", 401)
	}
	if err := p.updateAccount(id, "", nil, limit); err != nil {
		return cfg, "", nil, err
	}
	release, err := p.reserveAccount(id)
	if err != nil {
		return cfg, "", nil, err
	}
	cfg.HomeDir, cfg.Workdir = p.accountPaths(id)
	return cfg, id, release, nil
}
