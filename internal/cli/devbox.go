package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"omamox/internal/api"
	"omamox/internal/config"
	"omamox/internal/mcp"
	"omamox/internal/model"
	"omamox/internal/qemu"
)

// Compile-time assertion that *api.Client satisfies mcp.Backend directly.
var _ mcp.Backend = (*api.Client)(nil)

// resolveTargetHost resolves global --host / OMAMOX_HOST / --addr / OMAMOX_ADDR / default host
// into an effective daemon URL, bearer token, and remote flag.
func resolveTargetHost(hostOverride, addrOverride, tokenOverride string) (addr, token string, isRemote bool, err error) {
	if a := strings.TrimSpace(addrOverride); a != "" {
		return a, strings.TrimSpace(tokenOverride), true, nil
	}
	if a := strings.TrimSpace(os.Getenv("OMAMOX_ADDR")); a != "" {
		return a, strings.TrimSpace(tokenOverride), true, nil
	}

	hName := strings.TrimSpace(hostOverride)
	if hName == "" {
		hName = strings.TrimSpace(os.Getenv("OMAMOX_HOST"))
	}
	if strings.EqualFold(hName, "local") {
		return "", strings.TrimSpace(tokenOverride), false, nil
	}

	hosts, loadErr := config.LoadHosts()
	if hName != "" {
		if loadErr != nil {
			return "", "", false, loadErr
		}
		for _, h := range hosts {
			if h.Name == hName {
				tok := strings.TrimSpace(tokenOverride)
				if tok == "" {
					tok = h.Token
				}
				return h.URL, tok, true, nil
			}
		}
		return "", "", false, fmt.Errorf("unknown host %q (run 'omamox host ls' or 'omamox host add %s <url> --token <tok>')", hName, hName)
	}

	if loadErr == nil {
		for _, h := range hosts {
			if h.Default && !strings.EqualFold(h.Name, "local") && strings.TrimSpace(h.URL) != "" {
				tok := strings.TrimSpace(tokenOverride)
				if tok == "" {
					tok = h.Token
				}
				return h.URL, tok, true, nil
			}
		}
	}
	return "", strings.TrimSpace(tokenOverride), false, nil
}

// devBoxCreateFlags holds shared DevBox, cloud-init, and recipe flags for `new` and `run`.
type devBoxCreateFlags struct {
	isolateNetwork   *bool
	pureTailscaleSSH *bool
	noSSHForward     *bool
	noAcceptRoutes   *bool
	headless         *bool
	noDisplay        *bool
	cloudInitPath    *string
	recipeSpec       *string
}

func addDevBoxCreateFlags(fs *flag.FlagSet) *devBoxCreateFlags {
	f := &devBoxCreateFlags{
		isolateNetwork:   fs.Bool("isolate-network", false, "Isolate guest network from host LAN (RFC1918/link-local blocked)"),
		pureTailscaleSSH: fs.Bool("pure-tailscale-ssh", false, "Disable host SSH forwarding and rely purely on Tailscale SSH"),
		noSSHForward:     fs.Bool("no-ssh-forward", false, "Do not forward a host loopback SSH port to the guest"),
		noAcceptRoutes:   fs.Bool("no-accept-routes", false, "Pass --accept-routes=false to tailscale up inside the guest"),
		noDisplay:        fs.Bool("no-display", false, "Run without virtual display/VNC/USB devices (-vga none)"),
		cloudInitPath:    fs.String("cloud-init", "", "Path to custom #cloud-config YAML or #!/bin/bash setup script"),
		recipeSpec:       fs.String("recipe", "", "Recipe name or path to a local Markdown recipe (.md)"),
	}
	if fs.Lookup("headless") == nil {
		f.headless = fs.Bool("headless", false, "Run without virtual display/VNC/USB devices (-vga none; ideal for headless servers)")
	}
	return f
}

func applyDevBoxCreateFlags(fs *flag.FlagSet, f *devBoxCreateFlags, req *model.CreateVMRequest) (hasRecipe bool, err error) {
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })

	if set["isolate-network"] {
		v := *f.isolateNetwork
		req.IsolateNetwork = &v
	}
	if set["pure-tailscale-ssh"] {
		v := *f.pureTailscaleSSH
		req.PureTailscaleSSH = &v
	}
	if set["no-ssh-forward"] {
		v := *f.noSSHForward
		req.NoSSHForward = &v
	}
	if set["no-accept-routes"] {
		v := !*f.noAcceptRoutes
		req.TailscaleAcceptRoutes = &v
	}
	if f.headless != nil && set["headless"] {
		v := *f.headless
		req.Headless = &v
	} else if set["no-display"] {
		v := *f.noDisplay
		req.Headless = &v
	}

	if ciPath := strings.TrimSpace(*f.cloudInitPath); ciPath != "" {
		raw, rerr := readFileOrStdin(ciPath, 256*1024)
		if rerr != nil {
			return false, fmt.Errorf("read cloud-init script %q: %w", ciPath, rerr)
		}
		req.CloudInit = raw
	}

	recipeVal := strings.TrimSpace(*f.recipeSpec)
	if recipeVal != "" {
		hasRecipe = true
		expanded := expandHome(recipeVal)
		if fi, serr := os.Stat(expanded); serr == nil && !fi.IsDir() {
			raw, rerr := os.ReadFile(expanded)
			if rerr != nil {
				return true, fmt.Errorf("read recipe file %q: %w", expanded, rerr)
			}
			req.Recipe = string(raw)
		} else {
			req.Recipe = recipeVal
		}
	}
	return hasRecipe, nil
}

// windowsCreateFlags holds shared Windows 11, TPM, Secure Boot, VFIO, and Looking Glass flags for `new` and `run`.
type windowsCreateFlags struct {
	windows        *bool
	tpm            *bool
	secureBoot     *bool
	virtIOISO      *string
	pciRaw         stringSliceFlag
	lookingGlassMB *int
}

func addWindowsCreateFlags(fs *flag.FlagSet) *windowsCreateFlags {
	f := &windowsCreateFlags{
		windows:        fs.Bool("windows", false, "Windows 11 guest profile (Hyper-V enlightenments, localtime RTC, TPM 2.0, Secure Boot)"),
		tpm:            fs.Bool("tpm", false, "Attach swtpm TPM 2.0 emulator"),
		secureBoot:     fs.Bool("secure-boot", false, "Enable UEFI Secure Boot (q35 SMM + secboot OVMF)"),
		virtIOISO:      fs.String("virtio-iso", "", "VirtIO Windows drivers ISO image name or local path (e.g. virtio-win)"),
		lookingGlassMB: fs.Int("looking-glass", 0, "Looking Glass IVSHMEM framebuffer size in MB (16..512, e.g. 64)"),
	}
	fs.Var(&f.pciRaw, "pci", "PCI BDF(s) to pass through via vfio-pci (e.g. 01:00.0,01:00.1; repeatable)")
	return f
}

func applyWindowsCreateFlags(f *windowsCreateFlags, req *model.CreateVMRequest) error {
	if f == nil {
		return nil
	}
	req.Windows = *f.windows
	req.TPM = *f.tpm
	req.SecureBoot = *f.secureBoot
	req.LookingGlassMB = *f.lookingGlassMB

	virtioVal := strings.TrimSpace(*f.virtIOISO)
	if virtioVal != "" {
		virtioVal = expandHome(virtioVal)
		if _, statErr := os.Stat(virtioVal); statErr == nil {
			if abs, absErr := filepath.Abs(virtioVal); absErr == nil {
				virtioVal = abs
			}
		}
		req.VirtIOWinISO = virtioVal
	}

	if len(f.pciRaw) > 0 {
		var rawDevs []string
		for _, item := range f.pciRaw {
			rawDevs = append(rawDevs, splitCSV(item)...)
		}
		norm, err := qemu.ValidatePCIDevices(rawDevs)
		if err != nil {
			return err
		}
		req.PCIDevices = norm
	}
	return nil
}

// --- Host GPUs (VFIO discovery) ---

func cmdGPU(addrOverride string, client *api.Client, args []string) error {
	sub := "ls"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("gpu ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		gpus, err := client.HostGPUs()
		if err != nil {
			if isRemoteAddr(addrOverride) {
				return err
			}
			gpus = qemu.DetectHostGPUs()
		}
		if gpus == nil {
			gpus = []model.HostGPU{}
		}
		if *asJSON {
			return printJSON(gpus)
		}
		if len(gpus) == 0 {
			fmt.Println("No PCI VGA/3D GPUs detected on this host.")
			return nil
		}

		tw := newTabWriter()
		fmt.Fprintln(tw, "BDF\tVENDOR\tDEVICE\tIOMMU\tDRIVER\tAUDIO\tVFIO-READY")
		var readyGPUs []model.HostGPU
		for _, g := range gpus {
			vendor := g.Vendor
			if vendor == "" {
				vendor = g.VendorID
			}
			devID := strings.TrimPrefix(g.VendorID, "0x") + ":" + strings.TrimPrefix(g.DeviceID, "0x")
			iommu := g.IOMMUGroup
			if iommu == "" {
				iommu = "-"
			}
			drv := g.Driver
			if drv == "" {
				drv = "-"
			}
			audio := "-"
			if len(g.AudioBDFs) > 0 {
				audio = strings.Join(g.AudioBDFs, ",")
			}
			ready := "no"
			if g.VFIOReady {
				ready = "yes"
				readyGPUs = append(readyGPUs, g)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", g.BDF, vendor, devID, iommu, drv, audio, ready)
		}
		if err := tw.Flush(); err != nil {
			return err
		}

		if len(gpus) >= 2 {
			fmt.Println()
			if len(readyGPUs) > 0 {
				g := readyGPUs[0]
				devs := append([]string{g.BDF}, g.AudioBDFs...)
				fmt.Printf("Dual-GPU VFIO ready: pass --pci %s (plus --windows --looking-glass 64) to launch a GPU-accelerated Windows VM.\n", strings.Join(devs, ","))
			} else {
				fmt.Printf("Dual-GPU host detected (%d GPUs), but none are bound to vfio-pci yet.\n", len(gpus))
				fmt.Println("Bind the secondary dGPU with kernel param `vfio-pci.ids=<vendor:device>` or `sudo driverctl set-override <bdf> vfio-pci`.")
			}
		}
		return nil

	default:
		return fmt.Errorf("unknown gpu subcommand %q (expected ls)", sub)
	}
}

func readFileOrStdin(path string, maxBytes int64) (string, error) {
	if path == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, maxBytes+1))
		if err != nil {
			return "", err
		}
		if int64(len(b)) > maxBytes {
			return "", fmt.Errorf("input exceeds %d bytes", maxBytes)
		}
		return string(b), nil
	}
	p := expandHome(path)
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if int64(len(b)) > maxBytes {
		return "", fmt.Errorf("file %q exceeds %d bytes", p, maxBytes)
	}
	return string(b), nil
}

func flagWasSet(fs *flag.FlagSet, names ...string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		for _, n := range names {
			if f.Name == n {
				found = true
			}
		}
	})
	return found
}

// --- Tailscale direct SSH / Gliff helpers ---

// tailscaleTarget decides whether to connect directly over Tailscale for vm
// and returns "user@host" when the VM has a Tailscale address.
func tailscaleTarget(vm *model.VM, remote bool) (target string, wantDirect bool) {
	if vm == nil {
		return "", false
	}
	wantDirect = vm.PureTailscaleSSH || vm.SSHPort == 0 || remote
	host := strings.TrimSpace(vm.TailscaleDNS)
	if host == "" {
		host = strings.TrimSpace(vm.TailscaleIP)
	}
	if host == "" {
		return "", wantDirect
	}
	user := strings.TrimSpace(vm.Username)
	if user == "" {
		user = config.DefaultUsername
	}
	return user + "@" + host, wantDirect
}

func runDirectTailscaleSSH(ctx context.Context, target string, extra []string) error {
	// Prefer `tailscale ssh` when available so Pure Tailscale SSH VMs authenticate
	// via the Tailnet control plane without interactive OpenSSH known_hosts prompts.
	if tsBin, err := exec.LookPath("tailscale"); err == nil {
		tsArgs := []string{"ssh", target}
		if len(extra) > 0 {
			tsArgs = append(tsArgs, "--")
			tsArgs = append(tsArgs, extra...)
		}
		cmd := exec.CommandContext(ctx, tsBin, tsArgs...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitCodeError{code: exitErr.ExitCode()}
			}
			return err
		}
		return nil
	}
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		return errors.New("tailscale or ssh binary not found (install with: sudo pacman -S tailscale openssh)")
	}
	sshArgs := append([]string{target}, extra...)
	cmd := exec.CommandContext(ctx, sshBin, sshArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

// --- Host Management ---

func cmdHost(args []string) error {
	sub := "ls"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("host ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		hosts, err := config.LoadHosts()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(hosts)
		}
		hasRemoteDefault := false
		for _, h := range hosts {
			if h.Default {
				hasRemoteDefault = true
				break
			}
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "NAME\tURL\tTOKEN\tTAILSCALE-SSH\tDEFAULT")
		localDef := ""
		if !hasRemoteDefault {
			localDef = "*"
		}
		fmt.Fprintf(tw, "local\t(unix socket)\t-\t-\t%s\n", localDef)
		for _, h := range hosts {
			tok := "-"
			if h.Token != "" {
				if len(h.Token) > 4 {
					tok = "****" + h.Token[len(h.Token)-4:]
				} else {
					tok = "****"
				}
			}
			tsSSH := "no"
			if h.UseTailscaleSSH {
				tsSSH = "yes"
			}
			def := ""
			if h.Default {
				def = "*"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", h.Name, h.URL, tok, tsSSH, def)
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("host add", flag.ContinueOnError)
		token := fs.String("token", "", "API bearer token for this remote host")
		useTSSSH := fs.Bool("tailscale-ssh", false, "Use tailscale ssh instead of OpenSSH for terminals")
		setDefault := fs.Bool("default", false, "Make this host the default CLI target")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 2 {
			return errors.New("usage: omamox host add <name> <url> [--token <tok>] [--tailscale-ssh] [--default]")
		}
		name := strings.TrimSpace(fs.Arg(0))
		rawURL := strings.TrimRight(strings.TrimSpace(fs.Arg(1)), "/")
		if name == "" || strings.EqualFold(name, "local") || strings.ContainsAny(name, " \t\r\n/") {
			return fmt.Errorf("invalid host name %q", name)
		}
		if err := validateRemoteHostURL(name, rawURL); err != nil {
			return err
		}
		hosts, err := config.LoadHosts()
		if err != nil {
			return err
		}
		entry := model.RemoteHost{
			Name:            name,
			URL:             rawURL,
			Token:           strings.TrimSpace(*token),
			UseTailscaleSSH: *useTSSSH,
			Default:         *setDefault,
		}
		if entry.Default {
			for i := range hosts {
				hosts[i].Default = false
			}
		}
		replaced := false
		for i := range hosts {
			if hosts[i].Name == name {
				if entry.ID == "" {
					entry.ID = hosts[i].ID
				}
				if entry.Token == "" {
					entry.Token = hosts[i].Token
				}
				if !flagWasSet(fs, "tailscale-ssh") {
					entry.UseTailscaleSSH = hosts[i].UseTailscaleSSH
				}
				hosts[i] = entry
				replaced = true
				break
			}
		}
		if !replaced {
			hosts = append(hosts, entry)
		}
		if err := config.SaveHosts(hosts); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(entry)
		}
		defNote := ""
		if entry.Default {
			defNote = " (default)"
		}
		fmt.Printf("Saved host %q -> %s%s\n", entry.Name, entry.URL, defNote)
		return nil

	case "update", "edit":
		fs := flag.NewFlagSet("host update", flag.ContinueOnError)
		newName := fs.String("name", "", "Rename this host")
		newURL := fs.String("url", "", "Updated hypervisor URL")
		token := fs.String("token", "", "Updated API bearer token")
		clearToken := fs.Bool("clear-token", false, "Clear saved API bearer token")
		useTSSSH := fs.Bool("tailscale-ssh", false, "Use tailscale ssh instead of OpenSSH for terminals")
		setDefault := fs.Bool("default", false, "Make this host the default CLI target")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox host update <name> [--name <new>] [--url <url>] [--token <tok>|--clear-token] [--tailscale-ssh=true|false] [--default]")
		}
		if flagWasSet(fs, "token") && *clearToken {
			return errors.New("cannot specify both --token and --clear-token")
		}
		target := strings.TrimSpace(fs.Arg(0))
		if strings.EqualFold(target, "local") {
			return errors.New("cannot update built-in 'local' host")
		}
		hosts, err := config.LoadHosts()
		if err != nil {
			return err
		}
		idx := -1
		for i, h := range hosts {
			if h.Name == target {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("host %q not found", target)
		}
		updated := hosts[idx]
		if flagWasSet(fs, "name") {
			n := strings.TrimSpace(*newName)
			if n == "" || strings.EqualFold(n, "local") || strings.ContainsAny(n, " \t\r\n/") {
				return fmt.Errorf("invalid host name %q", n)
			}
			for i, h := range hosts {
				if i != idx && h.Name == n {
					return fmt.Errorf("host %q already exists", n)
				}
			}
			updated.Name = n
		}
		if flagWasSet(fs, "url") {
			u := strings.TrimRight(strings.TrimSpace(*newURL), "/")
			if err := validateRemoteHostURL(updated.Name, u); err != nil {
				return err
			}
			updated.URL = u
		}
		if *clearToken {
			updated.Token = ""
		} else if flagWasSet(fs, "token") {
			updated.Token = strings.TrimSpace(*token)
		}
		if flagWasSet(fs, "tailscale-ssh") {
			updated.UseTailscaleSSH = *useTSSSH
		}
		if flagWasSet(fs, "default") {
			if *setDefault {
				for i := range hosts {
					hosts[i].Default = false
				}
			}
			updated.Default = *setDefault
		}
		hosts[idx] = updated
		if err := config.SaveHosts(hosts); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(updated)
		}
		fmt.Printf("Updated host %q -> %s\n", updated.Name, updated.URL)
		return nil

	case "use", "select", "connect":
		fs := flag.NewFlagSet("host use", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox host use <name|local>")
		}
		target := strings.TrimSpace(fs.Arg(0))
		hosts, err := config.LoadHosts()
		if err != nil {
			return err
		}
		if strings.EqualFold(target, "local") {
			for i := range hosts {
				hosts[i].Default = false
			}
			if err := config.SaveHosts(hosts); err != nil {
				return err
			}
			if *asJSON {
				return printJSON(map[string]any{"active": "local"})
			}
			fmt.Println("Switched default host to local.")
			return nil
		}
		found := -1
		for i := range hosts {
			if hosts[i].Name == target {
				found = i
				break
			}
		}
		if found < 0 {
			return fmt.Errorf("host %q not found", target)
		}
		for i := range hosts {
			hosts[i].Default = i == found
		}
		if err := config.SaveHosts(hosts); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(hosts[found])
		}
		fmt.Printf("Switched default host to %q (%s)\n", hosts[found].Name, hosts[found].URL)
		return nil

	case "rm", "delete", "remove":
		fs := flag.NewFlagSet("host rm", flag.ContinueOnError)
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox host rm <name>")
		}
		target := strings.TrimSpace(fs.Arg(0))
		if strings.EqualFold(target, "local") {
			return errors.New("cannot remove built-in 'local' host")
		}
		hosts, err := config.LoadHosts()
		if err != nil {
			return err
		}
		next := make([]model.RemoteHost, 0, len(hosts))
		found := false
		for _, h := range hosts {
			if h.Name == target {
				found = true
				continue
			}
			next = append(next, h)
		}
		if !found {
			return fmt.Errorf("host %q not found", target)
		}
		if err := config.SaveHosts(next); err != nil {
			return err
		}
		fmt.Printf("Removed host %q\n", target)
		return nil

	default:
		return fmt.Errorf("unknown host subcommand %q (expected ls, add, update, use, rm)", sub)
	}
}

func validateRemoteHostURL(name, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid host URL %q (must be http:// or https://)", rawURL)
	}
	if u.Scheme == "http" {
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		ip := net.ParseIP(host)
		isLoopback := host == "localhost" || (ip != nil && ip.IsLoopback())
		isTailnet := strings.HasSuffix(host, ".ts.net")
		if !isLoopback && !isTailnet {
			fmt.Fprintf(os.Stderr, "warning: host %q uses unencrypted http:// (%s); prefer https:// or a Tailscale .ts.net URL so bearer tokens are not sent in plaintext\n", name, rawURL)
		}
	}
	return nil
}

// --- Host Defaults ---

func cmdDefaults(client *api.Client, args []string) error {
	sub := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "show", "get", "status":
		fs := flag.NewFlagSet("defaults", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		defs, err := client.GetDefaults()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(defs)
		}
		printHostDefaults(defs)
		return nil

	case "set":
		fs := flag.NewFlagSet("defaults set", flag.ContinueOnError)
		isolate := fs.Bool("isolate-network", false, "Isolate guest networks from host LAN by default")
		pureTS := fs.Bool("pure-tailscale-ssh", false, "Use pure Tailscale SSH (no host SSH port forward) by default")
		acceptRoutes := fs.Bool("accept-routes", true, "Accept Tailscale subnet routes inside new VMs by default")
		noAcceptRoutes := fs.Bool("no-accept-routes", false, "Disable Tailscale --accept-routes by default")
		headless := fs.Bool("headless", false, "Run new VMs in headless mode (-vga none) by default")
		defVCPUs := fs.Int("vcpus", 0, "Default vCPU count for new VMs (0 = use preset)")
		defMemMB := fs.Int("mem", 0, "Default RAM in MB for new VMs (0 = use preset)")
		defDiskGB := fs.Int("disk", 0, "Default disk size in GB for new VMs (0 = use preset)")
		defAutoStart := fs.Bool("auto-start", false, "Enable auto-start on daemon boot for new non-ephemeral VMs by default")
		hostMemReserve := fs.Int("host-mem-reserve", 0, "Host RAM reserve in MB for admission control (0 = disabled)")
		hostDiskReserve := fs.Int("host-disk-reserve", 0, "Minimum free host disk space in GB for VM creation/snapshots (0 = disabled)")
		maxVMs := fs.Int("max-vms", 0, "Maximum number of VMs allowed on this host (0 = unlimited)")
		snapKeep := fs.Int("snapshot-keep", 0, "Default number of snapshots to retain when pruning (0 = unlimited)")
		cloudInitFile := fs.String("cloud-init", "", "Path to default cloud-init YAML or #!/bin/bash script")
		clearCloudInit := fs.Bool("clear-cloud-init", false, "Clear default cloud-init script")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}

		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

		if set["cloud-init"] && *clearCloudInit {
			return errors.New("cannot specify both --cloud-init and --clear-cloud-init")
		}
		if set["accept-routes"] && set["no-accept-routes"] {
			return errors.New("cannot specify both --accept-routes and --no-accept-routes")
		}
		var req model.UpdateHostDefaultsRequest
		if set["isolate-network"] {
			v := *isolate
			req.IsolateNetwork = &v
		}
		if set["pure-tailscale-ssh"] {
			v := *pureTS
			req.PureTailscaleSSH = &v
		}
		if set["accept-routes"] {
			v := *acceptRoutes
			req.TailscaleAcceptRoutes = &v
		} else if set["no-accept-routes"] {
			v := !*noAcceptRoutes
			req.TailscaleAcceptRoutes = &v
		}
		if set["headless"] {
			v := *headless
			req.Headless = &v
		}
		if set["vcpus"] {
			v := *defVCPUs
			req.DefaultVCPUs = &v
		}
		if set["mem"] {
			v := *defMemMB
			req.DefaultMemoryMB = &v
		}
		if set["disk"] {
			v := *defDiskGB
			req.DefaultDiskGB = &v
		}
		if set["auto-start"] {
			v := *defAutoStart
			req.DefaultAutoStart = &v
		}
		if set["host-mem-reserve"] {
			v := *hostMemReserve
			req.HostMemReserveMB = &v
		}
		if set["host-disk-reserve"] {
			v := *hostDiskReserve
			req.HostDiskReserveGB = &v
		}
		if set["max-vms"] {
			v := *maxVMs
			req.MaxVMs = &v
		}
		if set["snapshot-keep"] {
			v := *snapKeep
			req.SnapshotKeep = &v
		}
		if set["cloud-init"] {
			raw, err := readFileOrStdin(*cloudInitFile, 256*1024)
			if err != nil {
				return fmt.Errorf("read cloud-init %q: %w", *cloudInitFile, err)
			}
			req.DefaultCloudInit = &raw
		} else if *clearCloudInit {
			empty := ""
			req.DefaultCloudInit = &empty
		}

		defs, err := client.SetDefaults(req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(defs)
		}
		fmt.Println("Updated host defaults:")
		printHostDefaults(defs)
		return nil

	default:
		return fmt.Errorf("unknown defaults subcommand %q (expected show, set)", sub)
	}
}

func printHostDefaults(d *model.HostDefaults) {
	if d == nil {
		return
	}
	fmt.Printf("Isolate Network:         %v\n", d.IsolateNetwork)
	fmt.Printf("Pure Tailscale SSH:      %v\n", d.PureTailscaleSSH)
	fmt.Printf("Tailscale Accept Routes: %v\n", d.TailscaleAcceptRoutes)
	fmt.Printf("Headless Display:        %v\n", d.Headless)
	if d.DefaultVCPUs > 0 || d.DefaultMemoryMB > 0 || d.DefaultDiskGB > 0 {
		fmt.Printf("Default Sizing:          %d vCPU / %d MB RAM / %d GB disk\n", d.DefaultVCPUs, d.DefaultMemoryMB, d.DefaultDiskGB)
	}
	if d.DefaultAutoStart {
		fmt.Printf("Default Auto-Start:      %v\n", d.DefaultAutoStart)
	}
	if d.HostMemReserveMB > 0 {
		fmt.Printf("Host Memory Reserve:     %d MB\n", d.HostMemReserveMB)
	}
	if d.HostDiskReserveGB > 0 {
		fmt.Printf("Host Disk Reserve:       %d GB\n", d.HostDiskReserveGB)
	}
	if d.MaxVMs > 0 {
		fmt.Printf("Max VMs:                 %d\n", d.MaxVMs)
	}
	if d.SnapshotKeep > 0 {
		fmt.Printf("Snapshot Retention:      keep %d\n", d.SnapshotKeep)
	}
	if strings.TrimSpace(d.DefaultCloudInit) == "" {
		fmt.Printf("Default Cloud-Init:      (none)\n")
	} else {
		firstLine := strings.SplitN(strings.TrimSpace(d.DefaultCloudInit), "\n", 2)[0]
		fmt.Printf("Default Cloud-Init:      %d bytes (%s)\n", len(d.DefaultCloudInit), firstLine)
	}
}

// --- Templates ---

func cmdTemplate(client *api.Client, args []string) error {
	sub := "ls"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("template ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		imgs, err := client.ListImages()
		if err != nil {
			return err
		}
		templates := make([]*model.Image, 0, len(imgs))
		for _, img := range imgs {
			if img != nil && img.Kind == model.ImageKindBase {
				templates = append(templates, img)
			}
		}
		if *asJSON {
			return printJSON(templates)
		}
		if len(templates) == 0 {
			fmt.Println("No base templates yet. Save one from a VM with: omamox template save <vm> <name>")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "NAME\tFORMAT\tSIZE\tTINY-READY\tDESCRIPTION")
		for _, img := range templates {
			tiny := "no"
			if img.TinyReady {
				tiny = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				img.Name, img.Format, formatBytes(uint64(img.SizeBytes)), tiny, img.Description)
		}
		return tw.Flush()

	case "save", "seal":
		fs := flag.NewFlagSet("template save", flag.ContinueOnError)
		desc := fs.String("desc", "", "Template description")
		tinyReady := fs.Bool("tiny-ready", true, "Mark sealed template as Omarchy Tiny ready")
		sysprep := fs.Bool("sysprep", false, "Run Windows Sysprep (/generalize /oobe /shutdown) before sealing a running Windows VM")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 2 {
			return errors.New("usage: omamox template save <vm> <name> [--desc ...] [--sysprep]")
		}
		img, err := client.SealVM(fs.Arg(0), model.SealVMRequest{
			ImageName:   fs.Arg(1),
			Description: *desc,
			TinyReady:   *tinyReady,
			Sysprep:     *sysprep,
		})
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(img)
		}
		fmt.Printf("Saved template %q from VM %q (%s)\n", img.Name, fs.Arg(0), formatBytes(uint64(img.SizeBytes)))
		return nil

	case "rm", "delete", "remove":
		fs := flag.NewFlagSet("template rm", flag.ContinueOnError)
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox template rm <name>")
		}
		if err := client.DeleteImage(fs.Arg(0)); err != nil {
			return err
		}
		fmt.Printf("Removed template %q\n", fs.Arg(0))
		return nil

	default:
		return fmt.Errorf("unknown template subcommand %q (expected ls, save, rm)", sub)
	}
}

// --- Recipes ---

func cmdRecipe(client *api.Client, args []string) error {
	sub := "ls"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("recipe ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		list, err := client.ListRecipes()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(list)
		}
		if len(list) == 0 {
			fmt.Println("No recipes found.")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "NAME\tTITLE\tCATEGORY\tPRESET\tSOURCE\tDESCRIPTION")
		for _, r := range list {
			src := "user"
			if r.BuiltIn {
				src = "built-in"
			}
			cat := r.Category
			if cat == "" {
				cat = "-"
			}
			preset := r.Preset
			if preset == "" {
				preset = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Title, cat, preset, src, r.Description)
		}
		return tw.Flush()

	case "show", "get", "inspect":
		fs := flag.NewFlagSet("recipe show", flag.ContinueOnError)
		rawOnly := fs.Bool("raw", false, "Print raw Markdown recipe")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox recipe show <name> [--raw] [--json]")
		}
		rec, err := client.GetRecipe(fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(rec)
		}
		if *rawOnly {
			fmt.Print(rec.Raw)
			if !strings.HasSuffix(rec.Raw, "\n") {
				fmt.Println()
			}
			return nil
		}
		fmt.Printf("Name:        %s\n", rec.Name)
		fmt.Printf("Title:       %s\n", rec.Title)
		if rec.Description != "" {
			fmt.Printf("Description: %s\n", rec.Description)
		}
		if rec.Category != "" {
			fmt.Printf("Category:    %s\n", rec.Category)
		}
		if rec.Preset != "" {
			fmt.Printf("Preset:      %s\n", rec.Preset)
		}
		if rec.Mode != "" {
			fmt.Printf("Mode:        %s\n", rec.Mode)
		}
		if rec.Image != "" {
			fmt.Printf("Image:       %s\n", rec.Image)
		}
		src := "user"
		if rec.BuiltIn {
			src = "built-in"
		}
		fmt.Printf("Source:      %s\n", src)
		if rec.CloudInit != "" {
			fmt.Printf("\nSetup Script:\n%s", rec.CloudInit)
			if !strings.HasSuffix(rec.CloudInit, "\n") {
				fmt.Println()
			}
		}
		return nil

	case "save":
		fs := flag.NewFlagSet("recipe save", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox recipe save <file.md>")
		}
		raw, err := readFileOrStdin(fs.Arg(0), 256*1024)
		if err != nil {
			return fmt.Errorf("read recipe %q: %w", fs.Arg(0), err)
		}
		rec, err := client.SaveRecipe(raw)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(rec)
		}
		fmt.Printf("Saved recipe %q (%s)\n", rec.Name, rec.Title)
		return nil

	case "pull":
		fs := flag.NewFlagSet("recipe pull", flag.ContinueOnError)
		force := fs.Bool("force", false, "Overwrite an existing recipe with the same name")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox recipe pull [--force] <https-url>")
		}
		rec, err := client.PullRecipe(strings.TrimSpace(fs.Arg(0)), *force)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(rec)
		}
		fmt.Printf("Pulled recipe %q (%s)\n", rec.Name, rec.Title)
		return nil

	case "rm", "delete", "remove":
		fs := flag.NewFlagSet("recipe rm", flag.ContinueOnError)
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox recipe rm <name>")
		}
		if err := client.DeleteRecipe(fs.Arg(0)); err != nil {
			return err
		}
		fmt.Printf("Removed recipe %q\n", fs.Arg(0))
		return nil

	default:
		return fmt.Errorf("unknown recipe subcommand %q (expected ls, show, save, pull, rm)", sub)
	}
}

// --- Agentic VM Commands (screenshot, send-key, type, record) ---

func cmdScreenshot(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("screenshot", flag.ContinueOnError)
	outPath := fs.String("out", "", "Output PNG file path (use '-' for stdout)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox screenshot <vm> [--out shot.png]")
	}
	vmName := fs.Arg(0)
	pngBytes, err := client.ScreenshotVM(vmName)
	if err != nil {
		return err
	}
	dest := strings.TrimSpace(*outPath)
	if dest == "-" {
		_, err = os.Stdout.Write(pngBytes)
		return err
	}
	if dest == "" {
		dest = fmt.Sprintf("%s-%s.png", vmName, time.Now().Format("20060102-150405"))
	} else {
		dest = expandHome(dest)
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(dest, pngBytes, 0o644); err != nil {
		return err
	}
	fmt.Printf("Saved screenshot to %s (%s)\n", dest, formatBytes(uint64(len(pngBytes))))
	return nil
}

func cmdSendKey(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("send-key", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return errors.New("usage: omamox send-key <vm> <qcode...>")
	}
	vmName := fs.Arg(0)
	keys := fs.Args()[1:]
	if err := client.SendKeysVM(vmName, keys, ""); err != nil {
		return err
	}
	fmt.Printf("Sent keys %v to %s\n", keys, vmName)
	return nil
}

func cmdTypeText(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("type", flag.ContinueOnError)
	enter := fs.Bool("enter", false, "Append a trailing Enter/Return keystroke")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return errors.New("usage: omamox type <vm> <text>")
	}
	vmName := fs.Arg(0)
	text := strings.Join(fs.Args()[1:], " ")
	if *enter {
		text += "\n"
	}
	if err := client.SendKeysVM(vmName, nil, text); err != nil {
		return err
	}
	fmt.Printf("Typed %d char(s) to %s\n", len(text), vmName)
	return nil
}

func cmdClick(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("click", flag.ContinueOnError)
	button := fs.String("button", "left", "Mouse button: left, middle, or right")
	double := fs.Bool("double", false, "Send a double-click")
	normalized := fs.Bool("normalized", false, "Interpret x/y as normalized 0..1 coordinates")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return errors.New("usage: omamox click <vm> <x> <y> [--button left|right|middle] [--double] [--normalized]")
	}
	vmName := fs.Arg(0)
	x, err := strconv.ParseFloat(fs.Arg(1), 64)
	if err != nil {
		return fmt.Errorf("invalid x coordinate %q: %w", fs.Arg(1), err)
	}
	y, err := strconv.ParseFloat(fs.Arg(2), 64)
	if err != nil {
		return fmt.Errorf("invalid y coordinate %q: %w", fs.Arg(2), err)
	}
	action := "click"
	if *double {
		action = "double_click"
	}
	if err := client.MouseVM(vmName, model.MouseRequest{
		Action:     action,
		X:          x,
		Y:          y,
		Normalized: *normalized,
		Button:     *button,
	}); err != nil {
		return err
	}
	if *double {
		fmt.Printf("Double-clicked (%g, %g) on %s (%s)\n", x, y, vmName, *button)
	} else {
		fmt.Printf("Clicked (%g, %g) on %s (%s)\n", x, y, vmName, *button)
	}
	return nil
}

func cmdMouse(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("mouse", flag.ContinueOnError)
	button := fs.String("button", "left", "Mouse button: left, middle, or right")
	normalized := fs.Bool("normalized", false, "Interpret coordinates as normalized 0..1 values")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return errors.New("usage: omamox mouse <vm> <move|click|double-click|down|up|scroll|drag> ... [--button left|right|middle] [--normalized]")
	}
	vmName := fs.Arg(0)
	action := strings.ToLower(strings.TrimSpace(fs.Arg(1)))
	rest := fs.Args()[2:]

	req := model.MouseRequest{
		Action:     action,
		Normalized: *normalized,
		Button:     *button,
	}
	parseCoord := func(raw, label string) (float64, error) {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid %s coordinate %q: %w", label, raw, err)
		}
		return v, nil
	}

	switch action {
	case "move", "click", "double-click", "double_click", "down", "up":
		if action == "double-click" {
			req.Action = "double_click"
		}
		if len(rest) != 2 {
			return fmt.Errorf("usage: omamox mouse <vm> %s <x> <y> [--button left|right|middle] [--normalized]", action)
		}
		var err error
		if req.X, err = parseCoord(rest[0], "x"); err != nil {
			return err
		}
		if req.Y, err = parseCoord(rest[1], "y"); err != nil {
			return err
		}

	case "scroll":
		var deltaStr string
		switch len(rest) {
		case 1:
			deltaStr = rest[0]
		case 3:
			var err error
			if req.X, err = parseCoord(rest[0], "x"); err != nil {
				return err
			}
			if req.Y, err = parseCoord(rest[1], "y"); err != nil {
				return err
			}
			deltaStr = rest[2]
		default:
			return errors.New("usage: omamox mouse <vm> scroll [<x> <y>] <delta> [--normalized]")
		}
		delta, err := strconv.Atoi(deltaStr)
		if err != nil {
			return fmt.Errorf("invalid scroll delta %q: %w", deltaStr, err)
		}
		req.ScrollY = delta

	case "drag":
		if len(rest) != 4 {
			return errors.New("usage: omamox mouse <vm> drag <x1> <y1> <x2> <y2> [--button left|right|middle] [--normalized]")
		}
		var err error
		if req.X, err = parseCoord(rest[0], "x1"); err != nil {
			return err
		}
		if req.Y, err = parseCoord(rest[1], "y1"); err != nil {
			return err
		}
		if req.ToX, err = parseCoord(rest[2], "x2"); err != nil {
			return err
		}
		if req.ToY, err = parseCoord(rest[3], "y2"); err != nil {
			return err
		}

	default:
		return fmt.Errorf("unknown mouse action %q (expected move, click, double-click, down, up, scroll, drag)", action)
	}

	if err := client.MouseVM(vmName, req); err != nil {
		return err
	}
	fmt.Printf("Sent mouse %s to %s\n", req.Action, vmName)
	return nil
}

func cmdWait(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	waitFor := fs.String("for", "agent", "Readiness condition: agent, running, or ssh")
	timeoutSec := fs.Int("timeout", 60, "Timeout in seconds (1..600)")
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox wait <vm> [--for agent|running|ssh] [--timeout 60] [--json]")
	}
	res, err := client.WaitVM(fs.Arg(0), model.WaitRequest{
		For:        *waitFor,
		TimeoutSec: *timeoutSec,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(res)
	}
	fmt.Printf("%s ready (%s, %dms)\n", res.VM, res.For, res.ElapsedMs)
	return nil
}

func cmdFile(client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox file read <vm> <guest-path> [--base64] [--out <local>] | write <vm> <guest-path> [--from <local>] [--append] [--base64]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "read", "get", "cat":
		fs := flag.NewFlagSet("file read", flag.ContinueOnError)
		asBase64 := fs.Bool("base64", false, "Output file content as base64")
		outPath := fs.String("out", "", "Optional local file path to save the guest file")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: omamox file read <vm> <guest-path> [--base64] [--out <local-path>]")
		}
		vmName, guestPath := fs.Arg(0), fs.Arg(1)
		dest := strings.TrimSpace(*outPath)
		if dest != "" {
			res, err := client.ReadGuestFile(vmName, guestPath, true)
			if err != nil {
				return err
			}
			raw, err := base64.StdEncoding.DecodeString(res.Content)
			if err != nil {
				return fmt.Errorf("decode guest file base64: %w", err)
			}
			dest = expandHome(dest)
			if dir := filepath.Dir(dest); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			if err := os.WriteFile(dest, raw, 0o644); err != nil {
				return err
			}
			fmt.Printf("Saved %s:%s to %s (%d bytes)\n", vmName, res.Path, dest, len(raw))
			return nil
		}
		res, err := client.ReadGuestFile(vmName, guestPath, *asBase64)
		if err != nil {
			return err
		}
		_, err = io.WriteString(os.Stdout, res.Content)
		return err

	case "write", "put":
		fs := flag.NewFlagSet("file write", flag.ContinueOnError)
		fromPath := fs.String("from", "", "Local file path to upload (reads stdin if omitted)")
		appendMode := fs.Bool("append", false, "Append to guest file instead of truncating")
		inBase64 := fs.Bool("base64", false, "Input content is already base64-encoded")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: omamox file write <vm> <guest-path> [--from <local-path>] [--append] [--base64]")
		}
		vmName, guestPath := fs.Arg(0), fs.Arg(1)
		var raw []byte
		var err error
		if src := strings.TrimSpace(*fromPath); src != "" && src != "-" {
			raw, err = os.ReadFile(expandHome(src))
		} else {
			raw, err = io.ReadAll(io.LimitReader(os.Stdin, qemu.MaxGuestFileBytes+1))
		}
		if err != nil {
			return fmt.Errorf("read input content: %w", err)
		}
		req := model.GuestFileRequest{
			Path:   guestPath,
			Append: *appendMode,
		}
		if *inBase64 {
			req.Content = strings.TrimSpace(string(raw))
			req.Base64 = true
		} else if len(raw) > qemu.MaxGuestFileBytes {
			return fmt.Errorf("input exceeds %d byte limit", qemu.MaxGuestFileBytes)
		} else if utf8.Valid(raw) && !strings.ContainsRune(string(raw), 0) {
			req.Content = string(raw)
		} else {
			req.Content = base64.StdEncoding.EncodeToString(raw)
			req.Base64 = true
		}
		res, err := client.WriteGuestFile(vmName, req)
		if err != nil {
			return err
		}
		fmt.Printf("Wrote %d bytes to %s:%s\n", res.SizeBytes, vmName, res.Path)
		return nil

	default:
		return fmt.Errorf("unknown file subcommand %q (expected read, write)", sub)
	}
}

func cmdRecord(isRemote bool, client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox record start <vm> [--out file.mp4] [--fps 10] | stop <vm> | status <vm> | ls [vm]")
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "start":
		fs := flag.NewFlagSet("record start", flag.ContinueOnError)
		outPath := fs.String("out", "", "Output .mp4 file path on the daemon host")
		fps := fs.Int("fps", 10, "Frames per second (1..30)")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox record start <vm> [--out file.mp4] [--fps 10]")
		}
		targetPath := strings.TrimSpace(*outPath)
		if targetPath != "" && !isRemote {
			targetPath = expandHome(targetPath)
			if abs, err := filepath.Abs(targetPath); err == nil {
				targetPath = abs
			}
		}
		st, err := client.StartRecording(fs.Arg(0), targetPath, *fps)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("Recording %s -> %s (%d fps)\n", st.VM, st.Path, st.FPS)
		return nil

	case "stop":
		fs := flag.NewFlagSet("record stop", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox record stop <vm>")
		}
		st, err := client.StopRecording(fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("Stopped recording %s -> %s (%s, %d frames)\n", st.VM, st.Path, formatBytes(uint64(max(st.SizeBytes, 0))), st.Frames)
		return nil

	case "status":
		fs := flag.NewFlagSet("record status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox record status <vm>")
		}
		st, err := client.RecordingStatus(fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		if st.Active {
			fmt.Printf("VM:     %s (recording)\n", st.VM)
		} else {
			fmt.Printf("VM:     %s (idle)\n", st.VM)
		}
		if st.Path != "" {
			fmt.Printf("Path:   %s\n", st.Path)
		}
		if st.FPS > 0 {
			fmt.Printf("FPS:    %d\n", st.FPS)
		}
		if st.Frames > 0 || st.SizeBytes > 0 {
			fmt.Printf("Output: %d frames (%s)\n", st.Frames, formatBytes(uint64(max(st.SizeBytes, 0))))
		}
		if st.Error != "" {
			fmt.Printf("Error:  %s\n", st.Error)
		}
		return nil

	case "ls", "list":
		fs := flag.NewFlagSet("record ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		vmFilter := ""
		if fs.NArg() >= 1 {
			vmFilter = fs.Arg(0)
		}
		recs, err := client.ListRecordings(vmFilter)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(recs)
		}
		if len(recs) == 0 {
			fmt.Println("No recordings found.")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "VM\tSTATUS\tSIZE\tPATH")
		for _, r := range recs {
			state := "saved"
			if r.Active {
				state = "recording"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.VM, state, formatBytes(uint64(max(r.SizeBytes, 0))), r.Path)
		}
		return tw.Flush()

	default:
		return fmt.Errorf("unknown record subcommand %q (expected start, stop, status, ls)", sub)
	}
}

// --- Fleet Operations ---

type fleetHostTarget struct {
	name   string
	client *api.Client
}

func resolveFleetTargets(cfg config.Config, globalHost, addrOverride, tokenOverride string, allowAll bool) ([]fleetHostTarget, error) {
	selected := strings.TrimSpace(globalHost)
	if selected == "" {
		selected = strings.TrimSpace(os.Getenv("OMAMOX_HOST"))
	}
	if selected != "" {
		addr, tok, _, err := resolveTargetHost(selected, "", tokenOverride)
		if err != nil {
			return nil, err
		}
		return []fleetHostTarget{{name: selected, client: api.NewClientWithToken(cfg, addr, tok)}}, nil
	}
	if a := strings.TrimSpace(addrOverride); a != "" {
		return []fleetHostTarget{{name: a, client: api.NewClientWithToken(cfg, a, tokenOverride)}}, nil
	}
	if a := strings.TrimSpace(os.Getenv("OMAMOX_ADDR")); a != "" {
		return []fleetHostTarget{{name: a, client: api.NewClientWithToken(cfg, a, tokenOverride)}}, nil
	}
	if !allowAll {
		return nil, errors.New("refusing to target all hosts without --all (pass --all, or scope with global --host <name> / --addr <url>)")
	}
	if strings.TrimSpace(tokenOverride) != "" {
		return nil, errors.New("refusing to broadcast --token across multiple fleet hosts; pass global --host <name> or --addr <url>")
	}

	targets := []fleetHostTarget{
		{name: "local", client: api.NewClientWithToken(cfg, "", "")},
	}
	hosts, err := config.LoadHosts()
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		targets = append(targets, fleetHostTarget{
			name:   h.Name,
			client: api.NewClientWithToken(cfg, h.URL, h.Token),
		})
	}
	return targets, nil
}

type fleetVMRow struct {
	Host      string        `json:"host"`
	VM        string        `json:"vm"`
	State     model.VMState `json:"state"`
	IP        string        `json:"ip"`
	Tailscale string        `json:"tailscale"`
	Windows   bool          `json:"windows,omitempty"`
	Username  string        `json:"-"`
	client    *api.Client
}

type fleetExecResult struct {
	Host     string `json:"host"`
	VM       string `json:"vm"`
	Snapshot string `json:"snapshot,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Error    string `json:"error,omitempty"`
	OK       bool   `json:"ok"`
}

func gatherFleetVMs(targets []fleetHostTarget) ([]fleetVMRow, []string) {
	type hostRes struct {
		host   string
		client *api.Client
		vms    []*model.VM
		err    error
	}
	results := make([]hostRes, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(idx int, tgt fleetHostTarget) {
			defer wg.Done()
			vms, err := tgt.client.ListVMs()
			results[idx] = hostRes{host: tgt.name, client: tgt.client, vms: vms, err: err}
		}(i, t)
	}
	wg.Wait()

	var rows []fleetVMRow
	var errs []string
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", r.host, r.err))
			continue
		}
		for _, vm := range r.vms {
			ip := "-"
			if len(vm.GuestIPs) > 0 {
				ip = vm.GuestIPs[0]
			} else if vm.SSHPort > 0 {
				ip = fmt.Sprintf("127.0.0.1:%d", vm.SSHPort)
			}
			ts := vm.TailscaleDNS
			if ts == "" {
				ts = vm.TailscaleIP
			}
			if ts == "" {
				ts = vmTailnetCol(vm)
			}
			rows = append(rows, fleetVMRow{
				Host:      r.host,
				VM:        vm.Name,
				State:     vm.State,
				IP:        ip,
				Tailscale: ts,
				Windows:   vm.Windows,
				Username:  vm.Username,
				client:    r.client,
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Host != rows[j].Host {
			return rows[i].Host < rows[j].Host
		}
		return rows[i].VM < rows[j].VM
	})
	return rows, errs
}

func runFleetExecFanout(rows []fleetVMRow, cmdFor func(fleetVMRow) []string, snapPrefix string, timeoutSec, concurrency int) []fleetExecResult {
	if concurrency <= 0 {
		concurrency = 4
	}
	running := make([]fleetVMRow, 0, len(rows))
	for _, r := range rows {
		if r.State == model.StateRunning {
			running = append(running, r)
		}
	}
	out := make([]fleetExecResult, len(running))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	stamp := time.Now().UTC().Format("20060102-150405")

	for i, row := range running {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, target fleetVMRow) {
			defer wg.Done()
			defer func() { <-sem }()

			res := fleetExecResult{Host: target.Host, VM: target.VM}
			if snapPrefix != "" {
				snapName := snapPrefix + "-" + stamp
				if _, err := target.client.CreateSnapshot(target.VM, snapName); err != nil {
					res.Error = fmt.Sprintf("snapshot %q failed: %v", snapName, err)
					res.ExitCode = 1
					out[idx] = res
					return
				}
				res.Snapshot = snapName
			}

			execRes, err := target.client.ExecVM(target.VM, model.ExecRequest{
				Command:    cmdFor(target),
				TimeoutSec: timeoutSec,
			})
			if err != nil {
				res.Error = err.Error()
				res.ExitCode = 1
				out[idx] = res
				return
			}
			res.ExitCode = execRes.ExitCode
			res.Stdout = execRes.Stdout
			res.Stderr = execRes.Stderr
			res.OK = execRes.ExitCode == 0
			if !res.OK {
				res.Error = fmt.Sprintf("exit status %d", execRes.ExitCode)
			}
			out[idx] = res
		}(i, row)
	}
	wg.Wait()
	return out
}

func cmdFleet(cfg config.Config, globalHost, addrOverride, tokenOverride string, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox [--host <name>] fleet ls|exec|update [--all] ...")
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("fleet ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		targets, err := resolveFleetTargets(cfg, globalHost, addrOverride, tokenOverride, true)
		if err != nil {
			return err
		}
		rows, errs := gatherFleetVMs(targets)
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "warning: %s\n", e)
		}
		if len(errs) == len(targets) && len(targets) > 0 {
			return fmt.Errorf("failed to query fleet hosts: %s", strings.Join(errs, "; "))
		}
		if *asJSON {
			if rows == nil {
				rows = []fleetVMRow{}
			}
			return printJSON(rows)
		}
		if len(rows) == 0 {
			fmt.Println("No instances found across fleet.")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "HOST\tVM\tSTATE\tIP\tTAILSCALE")
		for _, r := range rows {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Host, r.VM, r.State, r.IP, r.Tailscale)
		}
		return tw.Flush()

	case "exec":
		before, after, hasDash := splitDoubleDash(rest)
		fs := flag.NewFlagSet("fleet exec", flag.ContinueOnError)
		allHosts := fs.Bool("all", false, "Target all saved hosts plus local")
		snapBefore := fs.Bool("snapshot-before", false, "Create a snapshot before running the command")
		timeoutSec := fs.Int("timeout", 60, "Per-VM command timeout in seconds")
		concurrency := fs.Int("concurrency", 4, "Maximum parallel VMs")
		asJSON := fs.Bool("json", false, "Print JSON output")
		var cmdArgs []string
		if hasDash {
			if err := parseFlags(fs, before); err != nil {
				return err
			}
			cmdArgs = after
		} else {
			if err := fs.Parse(rest); err != nil {
				return err
			}
			cmdArgs = fs.Args()
		}
		if len(cmdArgs) == 0 {
			return errors.New("usage: omamox [--host <name>] fleet exec [--all] [--snapshot-before] -- <cmd...>")
		}

		targets, err := resolveFleetTargets(cfg, globalHost, addrOverride, tokenOverride, *allHosts)
		if err != nil {
			return err
		}
		rows, errs := gatherFleetVMs(targets)
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "warning: %s\n", e)
		}
		if len(errs) == len(targets) && len(targets) > 0 {
			return fmt.Errorf("failed to query fleet hosts: %s", strings.Join(errs, "; "))
		}
		snapPrefix := ""
		if *snapBefore {
			snapPrefix = "pre-exec"
		}
		results := runFleetExecFanout(rows, func(fleetVMRow) []string { return cmdArgs }, snapPrefix, *timeoutSec, *concurrency)
		return printFleetExecResults(results, *asJSON)

	case "update":
		fs := flag.NewFlagSet("fleet update", flag.ContinueOnError)
		allHosts := fs.Bool("all", false, "Target all saved hosts plus local")
		snapBefore := fs.Bool("snapshot-before", false, "Create pre-update-YYYYMMDD-HHMMSS snapshot before updating")
		timeoutSec := fs.Int("timeout", 300, "Per-VM update timeout in seconds")
		concurrency := fs.Int("concurrency", 4, "Maximum parallel VMs")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}

		targets, err := resolveFleetTargets(cfg, globalHost, addrOverride, tokenOverride, *allHosts)
		if err != nil {
			return err
		}
		rows, errs := gatherFleetVMs(targets)
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "warning: %s\n", e)
		}
		if len(errs) == len(targets) && len(targets) > 0 {
			return fmt.Errorf("failed to query fleet hosts: %s", strings.Join(errs, "; "))
		}
		linuxRows := make([]fleetVMRow, 0, len(rows))
		for _, r := range rows {
			if r.Windows {
				continue
			}
			linuxRows = append(linuxRows, r)
		}
		snapPrefix := ""
		if *snapBefore {
			snapPrefix = "pre-update"
		}
		results := runFleetExecFanout(linuxRows, func(r fleetVMRow) []string {
			user := strings.TrimSpace(r.Username)
			if user == "" {
				user = config.DefaultUsername
			}
			return []string{"runuser", "-u", user, "--", "bash", "-lc", "omarchy-update --noconfirm"}
		}, snapPrefix, *timeoutSec, *concurrency)
		return printFleetExecResults(results, *asJSON)

	default:
		return fmt.Errorf("unknown fleet subcommand %q (expected ls, exec, update)", sub)
	}
}

func printFleetExecResults(results []fleetExecResult, asJSON bool) error {
	if asJSON {
		if results == nil {
			results = []fleetExecResult{}
		}
		if err := printJSON(results); err != nil {
			return err
		}
		for _, r := range results {
			if !r.OK {
				return exitCodeError{code: 1}
			}
		}
		return nil
	}
	if len(results) == 0 {
		fmt.Println("No running instances matched.")
		return nil
	}
	okCount := 0
	for _, r := range results {
		status := "FAIL"
		if r.OK {
			status = "OK"
			okCount++
		}
		snapNote := ""
		if r.Snapshot != "" {
			snapNote = fmt.Sprintf(" [snap:%s]", r.Snapshot)
		}
		fmt.Printf("[%s] %s/%s%s", status, r.Host, r.VM, snapNote)
		if r.Error != "" && !r.OK {
			fmt.Printf(" — %s", r.Error)
		}
		fmt.Println()
		if out := strings.TrimSpace(r.Stdout); out != "" {
			for _, line := range strings.Split(out, "\n") {
				fmt.Printf("  %s\n", line)
			}
		}
		if errOut := strings.TrimSpace(r.Stderr); errOut != "" {
			for _, line := range strings.Split(errOut, "\n") {
				fmt.Fprintf(os.Stderr, "  %s\n", line)
			}
		}
	}
	fmt.Printf("Summary: %d/%d succeeded\n", okCount, len(results))
	if okCount < len(results) {
		return exitCodeError{code: 1}
	}
	return nil
}

// --- Built-in Stdio MCP Server ---

func cmdMCP(cfg config.Config, globalHost, addrOverride, tokenOverride string, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	vmName := fs.String("vm", "", "Pre-bind the active session VM for MCP tools")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	addr, tok, _, err := resolveTargetHost(globalHost, addrOverride, tokenOverride)
	if err != nil {
		return err
	}
	client := api.NewClientWithToken(cfg, addr, tok)
	return mcp.NewServerWithActiveVM(client, strings.TrimSpace(*vmName)).Serve(os.Stdin, os.Stdout)
}
