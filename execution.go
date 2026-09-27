package main

import "net/http"

type preparedExecution struct {
	cfg       pluginConfig
	opts      agyOptions
	prompt    string
	pool      *accountPool
	accountID string
	releaseFn func()
}

func prepareExecution(req rpcExecutorRequest) (*preparedExecution, error) {
	cfg := currentConfig()
	opts := resolveExecutionOptions(req, cfg)
	p := currentPool()
	accountID := ""
	release := func() {}
	if p != nil {
		var err error
		cfg, accountID, release, err = p.selectNativeAccount(req, opts.ConversationID)
		if err != nil {
			return nil, err
		}
	}
	override, err := loadSystemPrompt(cfg)
	if err != nil {
		release()
		return nil, pError("system_prompt_error", err.Error(), http.StatusInternalServerError)
	}
	if override != "" {
		cfg.AgentPath, err = installPromptAgent(cfg, override)
		if err != nil {
			release()
			return nil, err
		}
	}
	prompt, err := buildPromptWithAgent(req.Payload, opts.ConversationID, cfg.Workdir, override)
	if err != nil {
		release()
		return nil, err
	}
	return &preparedExecution{cfg: cfg, opts: opts, prompt: prompt, pool: p, accountID: accountID, releaseFn: release}, nil
}

func (e *preparedExecution) release() {
	if e != nil && e.releaseFn != nil {
		e.releaseFn()
	}
}

func (e *preparedExecution) fail(err error) {
	if e != nil && e.pool != nil {
		e.pool.markFailure(e.accountID, err)
	}
}

func (e *preparedExecution) complete(conversationID string) {
	if e != nil && e.pool != nil {
		e.pool.recordConversation(conversationID, e.accountID)
	}
}
