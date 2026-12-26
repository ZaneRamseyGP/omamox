# Omamox

**A lean, single-binary Proxmox alternative built on QEMU — just for Omarchy Tiny and Full Omarchy.**

Run Omamox on your daily-driver **Omarchy** desktop as a personal workstation hypervisor, or deploy it on a dedicated **Omarchy Tiny** server as a shared DevBox hypervisor for your team or homelab. Control everything from the CLI, the embedded Web UI, the native Qt6 desktop app, or the built-in MCP server for AI agents.

![Omamox Dashboard](docs/screenshots/dashboard.png)

## Highlights

- **Single binary, zero Go dependencies**: Daemon, CLI, WebSocket server, Linux PTY bridge, NoCloud ISO9660 generator, Ed25519 SSH key manager, pure-Go QR code & PPM→PNG encoder, stdio MCP server, live Omarchy theme sync, and offline Web UI compiled into one `omamox` binary (`x86_64` & `aarch64`).
- **Omarchy Tiny & Full Omarchy**: Defaults to lean Tiny instances (~350 MB idle), or pass `--full` (auto-enabling 3D `virtio-gpu-gl` when supported) for a complete Hyprland desktop.
- **Instant Scratch VMs & Warm Standby**: Keep a pre-booted, paused Tiny standby ready for <1s launches (`omamox run --rm`, `omamox run --rm --control`).
- **Shared DevBox Isolation**: Network isolation (`--isolate-network`), zero-secret Tailscale OAuth minting, Pure Tailscale SSH (`--pure-tailscale-ssh` / `--no-ssh-forward`), `--no-accept-routes`, host-wide defaults, and named remote hosts (`--host`).
- **Templates & Shareable Markdown Recipes**: Seal VMs into Layer-2 base templates (`omamox template save`) or spin up repeatable appliances (Pi-hole, Agent Sandbox, etc.) from single-file Markdown recipes (`omamox recipe`).
- **Fleet Operations**: Inspect, run bounded-parallel commands, or update every running VM across all your hosts with optional pre-update snapshots (`omamox fleet update --snapshot-before`).
- **Agentic MCP & Video Recording**: Built-in stdio MCP server (`omamox mcp`), QMP screenshots, key/text injection, and live H.264 MP4 display recording (`omamox record`, `omamox run --record demo.mp4`).
- **Native Qt6 Desktop App**: Optional C++/Qt Quick desktop client powered by `libghostty-vt` (`make app`).

## Personal Workstation

```bash
# 1. Check KVM, QEMU, OVMF, and host readiness
omamox daemon doctor

# 2. Install & enable the systemd user service (or run 'omamox daemon' in the foreground)
omamox daemon install

# 3. Pull the Omarchy Cloud base image and open the embedded Web UI
omamox image pull omarchy-cloud
omamox open

# 4. Launch disposable scratch instances (auto-deleted on exit)
omamox run --rm              # SSH terminal
omamox run --rm --control    # Native desktop via Gliff
```

Every `omamox` subcommand is also available natively as **`omarchy vm ...`** via the `omarchy-vm` wrapper, and the native Quickshell Omarchy bar panel lives in [`packaging/omarchy-panel/`](packaging/omarchy-panel/).

**TCP authentication is enabled automatically** with a `0600` token at `~/.local/share/omamox/keys/api.token` to protect the host against QEMU guest loopback access (`10.0.2.2`) and DNS rebinding. Local CLI commands use the Unix socket (`omamoxd.sock`) with zero prompts; `omamox open` auto-unlocks the browser.

## Shared DevBox Hypervisor

Turn a bare-metal **Omarchy Tiny** server into a locked-down multi-VM DevBox host:

```bash
# 1. Configure zero-secret Tailscale OAuth (mints single-use ephemeral keys) & Tailscale Serve HTTPS
OMAMOX_TAILSCALE_OAUTH_SECRET=tskey-client-... \
  omamox tailscale set-oauth kClientId --tags tag:omamox --prefix devbox1
omamox tailscale serve on

# 2. Enforce host-wide isolation & Pure Tailscale SSH defaults for all new VMs
omamox defaults set \
  --isolate-network \
  --pure-tailscale-ssh \
  --no-accept-routes \
  --cloud-init ./team-base.sh

# 3. Register the remote hypervisor on your laptop
omamox host add devbox https://devbox1.<tailnet>.ts.net --token <api-token> --default
omamox ls                      # Queries devbox over HTTPS
omamox ssh dev1                # Connects directly via Tailscale SSH
omamox control dev1            # Streams desktop via Gliff over Tailscale
```

- **`--isolate-network`**: Blocks guest traffic to host RFC1918 and link-local networks via QEMU slirp guestfwd blackholes while keeping outbound internet and Tailscale working.
- **`--pure-tailscale-ssh` / `--no-ssh-forward`**: Disables host loopback SSH forwarding (`SSHPort = 0`); access flows exclusively through Tailscale SSH ACLs.
- **`--no-accept-routes`**: Passes `--accept-routes=false` to `tailscale up` so guests cannot reach advertised corporate/LAN subnets.

## Templates & Shareable Markdown Recipes

**Layer-2 Templates** seal any customized VM into a reusable copy-on-write base image:

```bash
omamox template save dev1 team-base --desc "Omarchy Cloud + team tools"
omamox template ls
omamox new alice --image team-base
```

**Recipes** are single-file Markdown blueprints (YAML frontmatter + `#cloud-config` or `#!/bin/bash` fenced block) you can share as a URL or pick directly from the **+ New Instance** modal:

```bash
omamox recipe ls
omamox recipe show pihole
omamox recipe pull https://example.com/recipes/dev-sandbox.md
omamox new dns1 --recipe pihole
omamox new box1 --recipe ./my-recipe.md
omamox new custom1 --cloud-init ./setup.sh
```

## Fleet Updates

Manage every running VM across `local` and all saved remote hosts in `~/.config/omamox/hosts.json`:

```bash
omamox fleet ls                                        # Unified HOST / VM / STATE / IP / TAILSCALE table
omamox fleet exec -- uname -r                          # Bounded parallel exec via QEMU Guest Agent
omamox fleet update --snapshot-before                  # Snapshot pre-update-YYYYMMDD-HHMM + run updates
omamox fleet update --host devbox --snapshot-before    # Scope to one hypervisor
```

## Agentic MCP & Video Recording

Omamox ships a zero-dependency stdio **MCP server** (`omamox mcp`) and direct CLI primitives so AI agents (`omabot`, Claude Code, Codex, Antigravity, Pi) can boot VMs, execute commands, inspect screenshots, send keystrokes, snapshot/rollback, and record H.264 MP4 evidence:

```bash
# Run the built-in MCP server over stdio (optionally targeting a remote --host)
omamox mcp [--host devbox]

# Direct CLI primitives
omamox screenshot dev1 --out shot.png
omamox send-key dev1 ctrl alt f2
omamox type dev1 "ls -la" --enter
omamox record start dev1 --out demo.mp4 --fps 10
omamox record status dev1
omamox record stop dev1

# Ephemeral recorded run (auto-stops & saves MP4 before cleanup)
omamox run --rm --record demo.mp4
```

## Windows 11, Dual-GPU VFIO Gaming & Disposable Masters

Omamox supports optional **Windows 11** VMs with Hyper-V enlightenments, NVIDIA Code 43 bypass, UEFI Secure Boot, `swtpm` TPM 2.0, dual-GPU VFIO passthrough (e.g. ROG Zephyrus G14 / hybrid laptops), Looking Glass IVSHMEM, unattended `Autounattend.xml` installs, and **disposable master templates** that preserve Secure Boot `OVMF_VARS` + TPM 2.0 state:

```bash
# 1. Inspect host GPUs, IOMMU groups, companion HDMI audio, and vfio-pci binding
omamox gpu ls

# 2. Pull the Fedora VirtIO Windows drivers ISO & import your Windows 11 ISO
omamox image pull virtio-win
omamox image import win11-iso ~/Downloads/Win11_x64.iso

# 3. Create an unattended Windows 11 master VM (auto-enables TPM 2.0, Secure Boot, UEFI & Autounattend.xml)
omamox new win11-setup --windows --iso win11-iso --virtio-iso virtio-win \
  --vcpus 8 --mem 16384 --disk 80 --user gamer --password "changeme"

# 4. Seal into a reusable master template (preserves OVMF_VARS + TPM 2.0 state; add --sysprep if running)
omamox template save win11-setup win11-master --sysprep --desc "Clean Windows 11 gaming master"

# 5. Launch a disposable copy-on-write Windows gaming clone with VFIO dGPU + Looking Glass
omamox run --rm --windows --image win11-master \
  --vcpus 8 --mem 16384 --pci 01:00.0,01:00.1 --looking-glass 64
```

Requires `swtpm` (`sudo pacman -S swtpm`) for TPM 2.0, `edk2-ovmf` for Secure Boot, and IOMMU + `vfio-pci` binding for secondary GPU passthrough.

## Native Qt6 App (`libghostty-vt`)

In addition to the embedded Web UI, Omamox includes a native C++/Qt6 Quick desktop app in [`app/`](app/) with a GPU-accelerated terminal powered by `libghostty-vt`, live Omarchy theme sync, multi-host switcher, recipe pills, and one-click Control/Recording:

```bash
make app          # Builds app/build/omamox-app via CMake (-j4)
./app/build/omamox-app
```

## Requirements & Building from Source

On Arch / Omarchy:

```bash
sudo pacman -S --needed qemu-base qemu-hw-display-virtio-vga edk2-ovmf openssh
```

Optional: `gliff` (native Hyprland remote desktop), `tailscale` (Tailnet enrollment & Serve), `ffmpeg` (MP4 display recording).

Build and install from source (Go 1.24+):

```bash
make build
make test
sudo make install PREFIX=/usr   # Installs omamox + omarchy-vm (enables 'omarchy vm ...')
```

Arch packaging files (`PKGBUILD`, `omarchy-vm`, `omamox.service`, `omamox-shutdown.service`, `virtual-omarchy.desktop`) live in [`packaging/arch/`](packaging/arch/).

### Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `OMAMOX_HOST` | *(local or default host)* | Saved remote host name from `~/.config/omamox/hosts.json` |
| `OMAMOX_LISTEN` | `127.0.0.1:8090` | Daemon HTTP + WebSocket listen address |
| `OMAMOX_TOKEN` | *(auto-generated `0600`)* | Override TCP API token (defaults to `~/.local/share/omamox/keys/api.token`) |
| `OMAMOX_ALLOW_HOSTS` | *(loopback, host, Tailnet)* | Extra comma-separated `Host` headers allowed on TCP requests |
| `OMAMOX_ADDR` | *(Unix socket)* | Direct daemon URL override (`https://host` or `http://host:8090`) |
| `OMAMOX_DATA_DIR` | `~/.local/share/omamox` | State, images, VMs, recipes, recordings, keys, and `ssh_config` |
| `OMAMOX_RUNTIME_DIR` | `$XDG_RUNTIME_DIR/omamox` | Daemon and QEMU runtime sockets |
| `OMAMOX_TAILSCALE_AUTHKEY` | *(empty)* | Env override for VM Tailscale auth key |
| `OMAMOX_TAILSCALE_OAUTH_SECRET` | *(empty)* | Tailscale OAuth client secret read by `omamox tailscale set-oauth` |
| `OMAMOX_CLOUD_IMAGE_URL` | *(manifest)* | Override HTTPS URL used by `omamox image pull omarchy-cloud` |

## License

[MIT](LICENSE)
