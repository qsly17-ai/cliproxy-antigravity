# Credentials and execution boundaries

This plugin launches the official AGY CLI as a child process. It is not a sandbox by itself.

- OAuth credentials can exist in both account HOME directories and CPA authentication files (`agy_token`). Back up and restrict access to both. Never publish these files or private chat logs.
- `dangerously_skip_permissions` defaults to false. `sandbox: true` passes a CLI option; actual isolation depends on that CLI version and the host environment.
- Replacement agents use `tools: []`. Without a non-empty override, default CLI tools and customizations may apply.
- Prompts are delivered over stdin, but the CLI may persist conversations and logs in its account HOME. These are private data.
- The plugin enforces a configurable process timeout and process-group cleanup on supported platforms. It does not promise immediate cancellation of every upstream operation on every client disconnect.
- Independent HOME directories separate account state, not operating-system privileges. Every process still has the CPA container's permissions.
- API keys and management keys are separate. The example deployment binds only localhost; expose it remotely only with appropriate access controls.
- Do not include credentials or private request text in public issues. Report source-level defects with synthetic reproduction inputs.

This project does not disable upstream policy enforcement or promise unrestricted model responses.
