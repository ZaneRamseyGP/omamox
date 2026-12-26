---
name: tailscale-exit
title: Tailscale Exit Node
description: Ultra-lean nano VM configured as a Tailscale exit node with IPv4 and IPv6 forwarding
category: networking
preset: nano
mode: tiny
---

# Tailscale Exit Node

Enables persistent Linux IPv4 and IPv6 packet forwarding and advertises the VM as a Tailscale exit node once enrolled on your tailnet.

```bash
#!/bin/bash
set -euo pipefail

cat <<'EOF' >/etc/sysctl.d/99-tailscale-exit.conf
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1
EOF
sysctl --system >/dev/null 2>&1 || true

if command -v tailscale >/dev/null 2>&1; then
  tailscale set --advertise-exit-node=true 2>/dev/null || true
fi
```
