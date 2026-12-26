---
name: pihole
title: Pi-hole DNS Ad Blocker
description: Network-wide DNS ad blocker running Pi-hole in Docker with persistent /srv/pihole config
category: homelab
preset: small
mode: tiny
ports: 8080:80, 5353:53/udp, 5353:53/tcp
---

# Pi-hole DNS Ad Blocker

Installs Docker if needed, creates persistent storage under `/srv/pihole`, and launches Pi-hole with its web admin interface on port 80 (forwarded to `127.0.0.1:8080`) and DNS on port 53 (forwarded to `127.0.0.1:5353`).

> Note: QEMU user-mode port forwards bind to host loopback (`127.0.0.1:5353`) for local testing only and are not reachable by other devices on your LAN. To serve LAN DNS, use bridged networking (`--network bridge`) or expose the VM over Tailscale.

```bash
#!/bin/bash
set -euo pipefail

if ! command -v docker >/dev/null 2>&1; then
  pacman -S --noconfirm --needed docker
fi
systemctl enable --now docker.service

mkdir -p /srv/pihole/etc-pihole /srv/pihole/etc-dnsmasq.d

if ! docker ps -a --format '{{.Names}}' | grep -qx pihole; then
  docker run -d \
    --name pihole \
    --restart unless-stopped \
    -p 53:53/tcp \
    -p 53:53/udp \
    -p 80:80/tcp \
    -e TZ=UTC \
    -e FTLCONF_dns_listeningMode=all \
    -v /srv/pihole/etc-pihole:/etc/pihole \
    -v /srv/pihole/etc-dnsmasq.d:/etc/dnsmasq.d \
    pihole/pihole:latest
fi
```
