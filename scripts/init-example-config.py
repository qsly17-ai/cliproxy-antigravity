#!/usr/bin/env python3
"""Generate a local example config with independent secrets; never overwrite it."""
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
output = root / "deploy" / "config.yaml"
output.parent.mkdir(parents=True, exist_ok=True)
template = (root / "examples" / "config.example.yaml").read_text(encoding="utf-8")
content = template.replace("REPLACE_API_KEY", secrets.token_hex(32)).replace(
    "REPLACE_MANAGEMENT_KEY", secrets.token_hex(32)
)
try:
    fd = os.open(output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
except FileExistsError:
    raise SystemExit("deploy/config.yaml already exists; left unchanged.")
with os.fdopen(fd, "w", encoding="utf-8") as handle:
    handle.write(content)
print("Created deploy/config.yaml. Save its API and management keys privately before first startup.")
