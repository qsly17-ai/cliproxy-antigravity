# Contributing

This repository derives from adeebahmad01/cliproxy-antigravity under MIT. Keep its copyright and notices.

Use synthetic inputs in tests; never add account directories, tokens or private conversations.

```bash
gofmt -w *.go scripts/*.go
CGO_ENABLED=1 go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o cliproxy-antigravity.so .
python3 scripts/abi_smoke.py ./cliproxy-antigravity.so
```

Validate plugin changes in an isolated CPA instance before replacing a production library. Match target architecture and libc. Keep README and the Chinese guide consistent with execution.go and prompt.go.
