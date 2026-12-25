# Omamox

**A lean, single-binary Proxmox alternative built on QEMU — just for Omarchy Tiny and Full Omarchy.**

Run Omamox on a bare-metal **Omarchy Tiny** box to turn a spare NUC or workstation into a dedicated VM appliance, or directly on your daily-driver **Omarchy** desktop. Control everything from a crisp CLI or the embedded, zero-dependency Web UI.

![Omamox Dashboard](docs/screenshots/dashboard.png)

## Highlights

- **Single binary, zero Go dependencies**: Daemon, CLI, WebSocket server, Linux PTY bridge, NoCloud ISO9660 generator, Ed25519 SSH key manager, pure-Go QR code generator, live Omarchy theme sync, and offline Web UI compiled into one `omamox` binary (`x86_64` & `aarch64`).
- **Omarchy Tiny & Full Omarchy**: Defaults to lean `--mode tiny` instances (~350 MB idle), or switch to `--mode full` (optionally with `--gpu` 3D `virtio-gpu-gl`) whenever you want a complete Hyprland desktop.
- **Instant access, zero friction**: Passwordless auto-login is ON by default, and Omamox generates a managed Ed25519 SSH key injected into every VM (`omamox ssh <name>`, `omamox run --rm`, `omamox exec`, `omamox cp`).
- **One-click Gliff + embedded VNC**: Stream a VM's native Hyprland desktop straight onto your screen with `omamox gliff <name>` (or `--headless`), or use the built-in browser VNC screen for ISO installs and recovery.
- **Built-in Web Terminal (Desktop & Mobile) & Phone QR Unlock**: Multi-tab SSH PTY terminal with one-click reconnect, instant snapshots, live Omarchy theme sync, touch keybar (`ESC`, `TAB`, `CTRL`, arrows), and a pure-SVG QR code for 1-scan phone unlock.
- **Sub-second warm standby pool & disposable scratch VMs**: Keep 1–5 pre-booted, paused standbys ready so `omamox run --rm` or `omamox new` launches in under a second and cleans up automatically on exit.
- **Automatic Tailnet enrollment (OAuth + Serve)**: Configure Tailscale OAuth (`set-oauth`) to mint single-use ephemeral keys with hostname prefixes (`set-prefix`), toggle `tailscale serve` in 1 click, and cleanly log out deleted VMs.
- **Live & offline snapshots, branching & portable backups**: Take RAM+disk snapshots via QMP (`savevm`), branch VMs directly from any snapshot (`omamox clone dev1@snap1 dev2`), and export/import portable `.tar.gz` VM archives.

## Screenshots

### Omarchy 4.6.3 Live — One-Click Gliff & Embedded VNC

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
omamox doctor

# 2. Start the daemon & embedded Web UI (http://127.0.0.1:8090)
omamox daemon

# Or install and enable the systemd user services (VMs survive daemon restarts & shut down gracefully on poweroff)
omamox systemd install

# 3. View the auto-generated API token to unlock the Web UI in your browser
omamox token
```

**Authentication is enabled automatically on TCP** to protect the host against QEMU guest loopback access (`10.0.2.2`) and DNS rebinding. On first start, the daemon generates a `0600` token at `~/.local/share/omamox/keys/api.token` (reused across restarts so browsers stay unlocked via an `HttpOnly; SameSite=Strict` cookie). Local CLI commands talk over the Unix socket (`omamoxd.sock`) and require no token.

Running on a headless bare-metal **Omarchy Tiny** box on your LAN or behind a custom hostname?

```bash
omamox daemon --listen 0.0.0.0:8090 --allow-hosts omamox.lan
```

## Golden Tiny Image & Warm Standby Pool

Install Omarchy once, seal it into a golden base image, and every new VM boots from an instant copy-on-write `qcow2` overlay:

```bash
# 1. Pull the official Omarchy ISO (or import a local ISO/qcow2) and boot a template VM
omamox image pull omarchy-iso
omamox new template --mode tiny --iso omarchy-4.6.3 --disk 30
omamox screen template

# 2. Inside the installed VM, run the first-boot prep script once
#    (installs qemu-guest-agent, openssh, tailscale; enables fast boot)
omamox image prep-script

# 3. Stop the template and seal it as your reusable "base" image
omamox stop template
omamox image seal template base --desc "Omarchy golden image" --tiny-ready
```

Want **sub-second launches**? Turn on the pre-warmed standby pool. Omamox keeps booted, paused VMs waiting in the background — when you run `omamox new` or click **⚡ Quick Tiny**, it claims a standby, resumes it via QMP, live-provisions hostname/user/SSH keys/Tailscale via `qemu-guest-agent`, and refills the pool automatically:

```bash
omamox pool set 2 --image base --preset small --mode tiny
omamox new dev1 --image base     # Claimed from standby pool in <1s
omamox pool status
omamox pool drain                # Set target to 0 and clean up standbys
```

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

```bash
# Create & run instances (tiny mode + passwordless login ON by default)
omamox new dev1 --image base --preset small --wait
omamox new desk1 --mode full --gpu --image base --preset medium --share code:~/Work --port 3000:3000
omamox run --rm --image base          # Disposable scratch VM: claim/boot, SSH in, auto-delete on exit

# Inspect, execute, copy & lifecycle
omamox ls                             # Shows live CPU %, RSS RAM, and [scratch] badges
omamox inspect dev1
omamox exec dev1 -- uname -a          # Run a guest command via qemu-guest-agent (preserves exit code)
omamox cp ./app.tar.gz dev1:/tmp/     # Copy files to/from a VM via managed SSH config
omamox start|stop|restart|pause|resume|kill dev1
omamox clone dev1 dev2 --start
omamox clone dev1@before-upgrade dev2 # Branch a new VM directly from a snapshot
omamox export dev1 dev1.omamox.tar.gz # Export stopped VM to portable .tar.gz
omamox import dev1.omamox.tar.gz --name dev1-restored
omamox shutdown                       # Gracefully stop all running VMs
omamox rm dev1 --force

# Access
omamox ssh dev1                       # Zero-config SSH via managed Ed25519 key
omamox gliff dev1                     # One-click native Hyprland remote desktop
omamox gliff dev1 --headless          # Private virtual Hyprland display
omamox console dev1                   # Direct serial console (Ctrl-] to detach)
omamox screen dev1                    # Open Web UI Desktop & VNC view

# Snapshots (live RAM+disk when running, disk-only when stopped)
omamox snap create dev1 before-upgrade
omamox snap ls dev1
omamox snap restore dev1 before-upgrade
omamox snap rm dev1 before-upgrade

# Images, pool, Tailnet, keys & diagnostics
omamox image pull omarchy-iso         # Pull official Omarchy ISO (or any https:// .iso/.qcow2/.zst URL)
omamox image ls
omamox pool set 2 --image base
omamox tailscale serve on|off
omamox tailscale set-oauth <id> --tags tag:omamox --prefix host1
omamox tailscale set-prefix host1
omamox tailscale status
omamox key
omamox keys add --label laptop @~/.ssh/id_ed25519.pub
omamox keys ls
omamox keys rm laptop
omamox logs dev1 --lines 100
omamox token                          # Print TCP API token to unlock the Web UI
omamox doctor
omamox version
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
sudo make install
```

Arch packaging files (`PKGBUILD`, `omamox.service`, `omamox-shutdown.service`, `Omamox.desktop`) live in [`packaging/arch/`](packaging/arch/) and support both `x86_64` and `aarch64`.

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

## License

[MIT](LICENSE)
