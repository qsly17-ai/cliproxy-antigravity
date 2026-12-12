# CLIProxy Antigravity · Native account pool edition

[中文实现与部署说明](docs/实现与部署说明.md)

[技术笔记：SillyTavern 如何用同一个模型列表接入 Antigravity Writer](docs/sillytavern-agy-writer.md) · 这是在酒馆内分流的独立实验，本仓库的 CPA 插件不包含该功能。

This is a source distribution derived from [adeebahmad01/cliproxy-antigravity](https://github.com/adeebahmad01/cliproxy-antigravity), preserving its MIT license. It adds CPA native authentication files, isolated account homes, quota-provider integration, and custom-agent prompt replacement. It is not an official Google or CLIProxyAPI project.

## Scope

The backend is a standalone **C ABI dynamic library** for CLIProxyAPI. It does not require a CPA core patch on the tested plugin-capable CPA v7.3.17 image. A customized management website used during development is **not included or required**: follow the terminal login and authentication-file setup in the Chinese guide if your management UI does not expose AGY login.

Tested deployment: Linux amd64, Debian 12/glibc, CPA `eceasy/cli-proxy-api:v7.3.17`, official `agy` 1.2.12. Other versions and platforms require their own validation. No prebuilt release is promised by this snapshot; build from source.

## Request path

```mermaid
flowchart LR
    Client[Client / SillyTavern] --> Middle[Optional intermediary / sub2api]
    Middle --> CPA[CPA: auth, selection, protocol translation]
    Client --> CPA
    CPA --> Plugin[AGY plugin: messages to text + account HOME]
    Plugin --> CLI[Official agy subprocess]
    CLI --> Google[Google backend]
    CLI --> Output[JSON / stream-json]
    Output --> Plugin
    Plugin --> CPA
```

CPA translates Responses requests into Chat Completions for this executor, and translates results back. The plugin only declares the formats it actually parses.

## Current prompt policy

**All requests routed to this plugin use the configured override when the prompt file is non-empty. There is no model-name or endpoint split.** Other CPA providers are outside this plugin's scope.

The plugin writes a content-addressed custom agent with `excludeDefaultComponents: true`, `inheritCustomizations: false`, and `tools: []`, then passes `--agent <name>` to `agy`. It removes incoming `system` and `developer` messages before flattening the conversation. This can remove character-card and formatting instructions sent by clients. It does not establish that all internal rules or upstream content filters are removed. Empty/missing prompt files skip the replacement agent. Account creation and the prompt-management API also maintain a legacy workspace `AGENTS.md`; manually emptying prompt.txt does not necessarily remove that file. Clear it through the prompt-management API or inspect it yourself, and start a new conversation when changing policy.

The example `*****` is a literal test prompt, not a special command or a guarantee of any model behavior. Put your own intended instructions in the prompt file.

## Build

```bash
CGO_ENABLED=1 go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o cliproxy-antigravity.so .
python3 scripts/abi_smoke.py ./cliproxy-antigravity.so
```

Use **c-shared**, not Go's `plugin` build mode. On Debian targets build against glibc, not Alpine/musl. For a reproducible example:

```bash
docker run --rm -v "$PWD:/src" -w /src golang:1.23-bookworm \
  sh -c 'CGO_ENABLED=1 go test ./... && CGO_ENABLED=1 go build -buildmode=c-shared -o cliproxy-antigravity.so .'
```

See [the deployment guide](docs/实现与部署说明.md) and [example configuration](examples/config.example.yaml). Do not commit generated credentials or account homes. Source tests, ABI smoke checks, and isolated CPA routing tests are documented in the guide; account login still needs the operator's own Google authorization.

## Limitations

- CLI message flattening is not native structured-message passthrough.
- Streaming forwards `agent_response` text, not a verified thinking-text channel. Thinking token counts do not imply exposed reasoning text.
- CLI built-in tools are disabled by the replacement agent. OpenAI tool-call emulation is a separate mechanism and does not make this a full coding-agent API.
- Quota refresh depends on interactive CLI status-line output, terminal behavior, login state, and completed onboarding.
- Account selection is performed by CPA; the plugin enforces account limits and conversation affinity. Persist account homes as well as CPA auth files.
- Content policy failures from the upstream service can still occur; this project does not promise parity with CPA's direct Antigravity provider.

## Attribution

Original project: [adeebahmad01/cliproxy-antigravity](https://github.com/adeebahmad01/cliproxy-antigravity). See [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). This repository publishes the customized plugin source, not Google's CLI binary, CPA binaries, production credentials, or private chat transcripts.
