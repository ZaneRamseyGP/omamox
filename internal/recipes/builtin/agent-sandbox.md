---
name: agent-sandbox
title: Agent Sandbox
description: Disposable isolated sandbox workspace for running AI coding agents and untrusted test suites
category: sandbox
preset: small
mode: tiny
---

# Agent Sandbox

Prepares a clean `/workspace` directory owned by the VM user for running coding agents, ephemeral builds, or untrusted test suites safely inside a disposable VM.

```bash
#!/bin/bash
set -euo pipefail

USER_NAME="${SUDO_USER:-omarchy}"

mkdir -p /workspace /tmp/agent-scratch
if id -u "$USER_NAME" >/dev/null 2>&1; then
  chown -R "$USER_NAME:$USER_NAME" /workspace /tmp/agent-scratch
fi
```
