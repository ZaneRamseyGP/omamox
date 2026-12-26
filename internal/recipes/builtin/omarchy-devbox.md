---
name: omarchy-devbox
title: Omarchy Devbox
description: Clean Omarchy Cloud developer workstation with workspace folders, git defaults, and dev tooling ready
category: development
preset: medium
mode: tiny
---

# Omarchy Devbox

Provisions a clean Omarchy Cloud developer workstation with `/home/omarchy/Work` ready, helpful git defaults, and mise/shell environment checks.

```bash
#!/bin/bash
set -euo pipefail

USER_NAME="${SUDO_USER:-omarchy}"
USER_HOME="$(getent passwd "$USER_NAME" | cut -d: -f6 || echo "/home/$USER_NAME")"

mkdir -p "$USER_HOME/Work" "$USER_HOME/.local/bin"
chown -R "$USER_NAME:$USER_NAME" "$USER_HOME/Work" "$USER_HOME/.local"

if command -v git >/dev/null 2>&1; then
  su - "$USER_NAME" -c 'git config --global init.defaultBranch main' || true
  su - "$USER_NAME" -c 'git config --global pull.rebase true' || true
fi
```
