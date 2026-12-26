# Omamox

**A lean, single-binary Proxmox alternative built on QEMU — just for Omarchy Tiny and Full Omarchy.**

Run Omamox on a bare-metal **Omarchy Tiny** box to turn a spare NUC or workstation into a dedicated VM appliance, or directly on your daily-driver **Omarchy** desktop. Control everything from a crisp CLI or the embedded, zero-dependency Web UI.

![Omamox Dashboard](docs/screenshots/dashboard.png)

## Highlights

- **Single binary, zero Go dependencies**: Daemon, CLI, WebSocket server, Linux PTY bridge, NoCloud ISO9660 generator, Ed25519 SSH key manager, pure-Go QR code generator, live Omarchy theme sync, and offline Web UI compiled into one `omamox` binary (`x86_64` & `aarch64`).
- **Omarchy Tiny & Full Omarchy**: Defaults to lean Tiny instances (~350 MB idle), or pass `--full` (auto-enabling 3D `virtio-gpu-gl` when supported) for a complete Hyprland desktop.
- **Zero-friction desktop & SSH access**: `omamox open` auto-starts the daemon and unlocks the Web UI in your browser with no token copy-paste; your host `~/.ssh/id_ed25519.pub` is auto-authorized on first boot alongside Omamox's managed Ed25519 key.
- **1-click Scratch Tiny & native Omarchy Bar Panel**: Launch disposable Tiny instances straight into remote desktop Control (`omamox run --rm --control`, auto-destroyed when the Gliff window closes) or Terminal (`omamox run --rm`), directly from `omarchy vm` / `omamox`, the Web UI, or the native Quickshell Omarchy bar panel (`packaging/omarchy-panel/`).
- **One-click Control (via Gliff) + embedded VNC**: Control a VM's native Hyprland desktop on your screen with `omamox control <name>` (or `omarchy vm control <name>` / `--headless`), or use the built-in browser Screen view for ISO installs and recovery.
- **Built-in Web Terminal (Desktop & Mobile) & Phone Access QR**: Multi-tab SSH/Serial terminal, live Omarchy theme sync, mobile touch keybar, and 1-scan Phone Access QR with inline Tailnet HTTPS Serve setup.
- **Sub-second warm standby & automatic golden image sealing**: Keep a pre-booted, paused Tiny standby ready for <1s launches, and run `omamox image seal <vm> base` directly on a running VM to auto-prep, shut down, and seal it in one step.
- **Automatic Tailnet enrollment (OAuth + Serve)**: Configure Tailscale OAuth (`set-oauth`) to mint single-use ephemeral keys with hostname prefixes (`set-prefix`), toggle `tailscale serve` in 1 click, and cleanly log out deleted VMs.
- **Live & offline snapshots, branching & portable backups**: Take RAM+disk snapshots via QMP (`savevm`), branch VMs directly from any snapshot (`omamox clone dev1@snap1 dev2`), and export/import portable `.tar.gz` VM archives.

## Screenshots

### Omarchy 4.6.3 Live — One-Click Control (via Gliff) & Embedded VNC

![Desktop and Gliff view running Omarchy 4.6.3](docs/screenshots/desktop-gliff.png)

### Create Instances & Drop Straight Into a Shell

<table>
  <tr>
    <td width="50%" valign="top">
      <img src="docs/screenshots/new-instance.png" alt="New Omarchy Instance modal" />
      <br /><sub>Pick Tiny or Full mode, preset, user, and passwordless auto-login — managed SSH key wired automatically.</sub>
    </td>
    <td width="50%" valign="top">
      <img src="docs/screenshots/terminal.png" alt="Built-in SSH PTY Web Terminal" />
      <br /><sub>Auto-connecting SSH PTY terminal with quick commands and serial console fallback.</sub>
    </td>
  </tr>
</table>

### Manage From Your Phone

<p align="center">
  <img src="docs/screenshots/mobile-terminal.png" width="340" alt="Responsive mobile web terminal with touch keybar" />
  <br /><sub>Responsive mobile layout with touch keybar (ESC, TAB, CTRL, arrows) for quick fixes over Tailscale.</sub>
</p>

## Quick Start

```bash
# 1. Check KVM, QEMU, OVMF, and host readiness
omamox daemon doctor

# 2. Install & enable the systemd user service (or run 'omamox daemon' in the foreground)
omamox daemon install

# 3. Open the embedded Web UI (auto-starts omamox.service & unlocks automatically)
omamox open
```

**Authentication is enabled automatically on TCP** to protect the host against QEMU guest loopback access (`10.0.2.2`) and DNS rebinding. On first start, the daemon generates a `0600` token at `~/.local/share/omamox/keys/api.token` and auto-authorizes your host `~/.ssh/id_ed25519.pub`. `omamox open` reads the local token and hands your browser a scrubbed `#unlock=` session cookie automatically; local CLI commands talk over the Unix socket (`omamoxd.sock`) with zero auth prompts.

Running on a headless bare-metal **Omarchy Tiny** box on your LAN or behind a custom hostname?

```bash
omamox daemon --listen 0.0.0.0:8090 --allow-hosts omamox.lan
```

## Omarchy Cloud Base Images & Instant Scratch VMs

Omamox is built around **Omarchy Cloud** UEFI GPT images (`cloud-init` NoCloud, `growpart`, `vkms` headless Hyprland, `gliff`, `qemu-guest-agent`, `tailscale`, and `docker` pre-wired) — every new VM boots directly from a thin copy-on-write `qcow2` overlay with zero manual installation:

```bash
# 1. Pull the Omarchy Cloud base image (or import a local omarchy-cloud-make / omarchy-cloud-export artifact)
omamox image pull omarchy-cloud
# Or import a local build (.qcow2, .raw, or .raw.zst):
omamox image import omarchy-cloud ~/omarchy-iso/release/omarchy-cloud-2026.12.25-x86_64.qcow2

# Other built-in pull shortcuts: omarchy-cloud-edge, omarchy-vm, omarchy-iso
omamox image pull omarchy-vm

# Optional: customize a running Omarchy Cloud VM and seal a Layer-2 template (delegates to omarchy-cloud-seal)
omamox image seal dev1 team-base --desc "Omarchy Cloud + team tools"
```

Once a base image is imported, turn on **Keep 1 Tiny warm for instant launch** in Web UI **Settings** (or `omamox pool set 1 --image omarchy-cloud`) for sub-second launches:

```bash
omamox run --rm              # Claim warm instance -> SSH shell -> auto-destroy on exit
omamox run --rm --control    # Claim warm instance -> native desktop via Gliff -> auto-destroy when closed
```

## Native Omarchy Bar Panel

Omamox ships a native Quickshell bar panel plugin in [`packaging/omarchy-panel/`](packaging/omarchy-panel/) (installed to `/usr/share/omamox/omarchy-panel/` by the Arch `PKGBUILD`). It polls `omamox panel-status` over the local Unix socket and puts **1-click Scratch Tiny (Control or Terminal)**, running instance controls (`Control`, `SSH`, `Stop`/`Start`), and **`+ New Instance`** / **`Open Web UI`** right in your Omarchy bar.

## Tailnet (Remote UI + Auto-Joining VMs)

Omamox pairs naturally with Tailscale in two ways:

1. **Reach the Web UI from your laptop or phone** with zero open firewall ports — enable Tailscale Serve with one command (or 1 click in the Web UI) and scan the **Phone QR** code to unlock instantly:

   ```bash
   omamox tailscale serve on
   ```

2. **Auto-enroll every new VM onto your Tailnet** via a Tailscale OAuth client (recommended — mints single-use ephemeral keys that never expire) or a reusable auth key (stored `0600`, never written to `state.json`), with an optional hostname prefix:

   ```bash
   # Recommended: Tailscale OAuth client (reads secret from OMAMOX_TAILSCALE_OAUTH_SECRET or stdin)
   OMAMOX_TAILSCALE_OAUTH_SECRET=tskey-client-... \
     omamox tailscale set-oauth kClientId --tags tag:omamox --prefix nuc1

   # Or a reusable auth key
   omamox tailscale set-key tskey-auth-... --tags tag:omarchy --prefix nuc1

   omamox new dev-ts --image base   # Joins Tailnet as nuc1-dev-ts with Tailscale SSH
   omamox new local --image base --no-tailscale
   ```

Once enrolled, Omamox surfaces each VM's `100.x.y.z` IP, MagicDNS hostname, and ready-to-run `gliff omarchy@dev-ts.<your-tailnet>.ts.net` command in both the CLI and Web UI.

## CLI Cheatsheet

Every `omamox` subcommand is also available natively as **`omarchy vm ...`** via the `omarchy-vm` wrapper installed alongside `omamox` (for example, `omarchy vm ls`, `omarchy vm new dev1`, `omarchy vm control dev1`, `omarchy vm run --rm --control`, `omarchy vm open`).

```bash
# Run & create instances (Tiny + passwordless login ON by default; --full auto-enables 3D GPU)
omamox run --rm                       # Disposable scratch Tiny -> SSH -> auto-delete on exit
omamox run --rm --control             # Disposable scratch Tiny -> Control via Gliff -> auto-delete when closed
omamox new dev1 --image base --size s --wait
omamox new desk1 --full --size m --image base --share ~/Work --port 3000:3000

# Inspect & lifecycle
omamox ls                             # Live CPU %, RSS RAM, and [scratch] badges
omamox start|stop|restart|rm dev1
omamox snap create|ls|restore|rm dev1 [snap]
omamox clone dev1@before-upgrade dev2 --start
omamox export dev1 dev1.omamox.tar.gz
omamox import dev1.omamox.tar.gz --name dev1-restored

# Access & desktop
omamox ssh dev1 [-- <cmd...>]         # Zero-config SSH via managed Ed25519 key
omamox ssh --serial dev1              # Direct serial console (Ctrl-] to detach)
omamox control dev1 [--headless]      # Control a VM's remote desktop via Gliff
omamox cp [-r] ./app.tar.gz dev1:/tmp/
omamox open [dev1|--new] [--print]    # Zero-token local Web UI launch

# Images, Tailnet, keys & daemon
omamox image pull omarchy-cloud       # Pull Omarchy Cloud base image (also: omarchy-vm, omarchy-iso, or https://...)
omamox image seal template base       # Auto-seals running VM (uses omarchy-cloud-seal on Cloud guests)
omamox image ls
omamox tailscale serve on|off
omamox tailscale set-oauth <id> --tags tag:omamox --prefix host1
omamox keys [ls|add|rm]
omamox daemon [install|doctor]
```

## Requirements & Building from Source

On Arch / Omarchy, only a lean QEMU stack is needed:

```bash
sudo pacman -S --needed qemu-base qemu-hw-display-virtio-vga edk2-ovmf openssh
```

Optional: `gliff` (one-click Hyprland remote desktop) and `tailscale` (automatic Tailnet enrollment).

Build and install from source (Go 1.24+):

```bash
make build
make test
sudo make install PREFIX=/usr   # Installs omamox + omarchy-vm (enables 'omarchy vm ...')
```

Arch packaging files (`PKGBUILD`, `omarchy-vm`, `omamox.service`, `omamox-shutdown.service`, `omamox.desktop` — presented as **Virtual Omarchy**) live in [`packaging/arch/`](packaging/arch/) and support both `x86_64` and `aarch64` (including packaging `packaging/omarchy-panel/*` into `/usr/share/omamox/omarchy-panel/`).

### Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `OMAMOX_LISTEN` | `127.0.0.1:8090` | Daemon HTTP + WebSocket listen address |
| `OMAMOX_TOKEN` | *(auto-generated `0600`)* | Override TCP API token (defaults to `~/.local/share/omamox/keys/api.token`) |
| `OMAMOX_ALLOW_HOSTS` | *(loopback, host, Tailnet)* | Extra comma-separated `Host` headers allowed on TCP requests |
| `OMAMOX_ADDR` | *(Unix socket)* | Target a remote daemon (`http://host:8090`) |
| `OMAMOX_DATA_DIR` | `~/.local/share/omamox` | State, images, VMs, keys, and `ssh_config` |
| `OMAMOX_RUNTIME_DIR` | `$XDG_RUNTIME_DIR/omamox` | Daemon and QEMU runtime sockets |
| `OMAMOX_TAILSCALE_AUTHKEY` | *(empty)* | Env override for VM Tailscale auth key |
| `OMAMOX_TAILSCALE_OAUTH_SECRET` | *(empty)* | Tailscale OAuth client secret read by `omamox tailscale set-oauth` |
| `OMAMOX_CLOUD_IMAGE_URL` | *(manifest)* | Override HTTPS URL used by `omamox image pull omarchy-cloud` |

## License

[MIT](LICENSE)
