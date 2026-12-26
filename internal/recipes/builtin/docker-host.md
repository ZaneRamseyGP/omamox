---
name: docker-host
title: Docker Homelab Host
description: Ready-to-use Docker and Compose host with /srv/stacks workspace for self-hosted services
category: homelab
preset: medium
mode: tiny
ports: 8080:8080
---

# Docker Homelab Host

Installs Docker and Docker Compose, enables `docker.service`, grants the default user Docker access, and prepares `/srv/stacks` for Compose projects.

```bash
#!/bin/bash
set -euo pipefail

USER_NAME="${SUDO_USER:-omarchy}"

if ! command -v docker >/dev/null 2>&1; then
  pacman -S --noconfirm --needed docker docker-compose
elif ! docker compose version >/dev/null 2>&1; then
  pacman -S --noconfirm --needed docker-compose
fi

systemctl enable --now docker.service
if id -u "$USER_NAME" >/dev/null 2>&1; then
  usermod -aG docker "$USER_NAME" || true
fi

mkdir -p /srv/stacks
if id -u "$USER_NAME" >/dev/null 2>&1; then
  chown -R "$USER_NAME:$USER_NAME" /srv/stacks
fi
```
