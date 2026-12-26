package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"omamox/internal/api"
	"omamox/internal/config"
	"omamox/internal/model"
)

// DetectedAgent describes an Omarchy coding agent discovered on the host.
type DetectedAgent struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Bin     string `json:"bin"`
	Default bool   `json:"default"`
}

type supportedAgentSpec struct {
	id    string
	label string
	bin   string
}

var supportedAgentSpecs = []supportedAgentSpec{
	{id: "agy", label: "Antigravity", bin: "agy"},
	{id: "claude", label: "Claude Code", bin: "claude"},
	{id: "codex", label: "Codex", bin: "codex"},
	{id: "opencode", label: "OpenCode", bin: "opencode"},
	{id: "pi", label: "Pi", bin: "pi"},
}

var piProviderEnvVars = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"OPENAI_API_KEY", "AZURE_OPENAI_API_KEY",
	"GEMINI_API_KEY", "GOOGLE_API_KEY",
	"DEEPSEEK_API_KEY", "OPENROUTER_API_KEY", "XAI_API_KEY", "MISTRAL_API_KEY",
	"GROQ_API_KEY", "CEREBRAS_API_KEY", "FIREWORKS_API_KEY", "TOGETHER_API_KEY",
	"HF_TOKEN", "COPILOT_GITHUB_TOKEN", "OPENCODE_API_KEY",
	"ZAI_API_KEY", "ZAI_CODING_CN_API_KEY", "MINIMAX_API_KEY", "MINIMAX_CN_API_KEY",
	"KIMI_API_KEY", "MOONSHOT_API_KEY", "NVIDIA_API_KEY", "AI_GATEWAY_API_KEY",
	"BASETEN_API_KEY", "META_API_KEY", "ANT_LING_API_KEY", "RADIUS_API_KEY",
	"TYPESAFE_API_KEY", "QWEN_TOKEN_PLAN_TEAM_API_KEY",
	"AWS_ACCESS_KEY_ID", "AWS_BEARER_TOKEN_BEDROCK",
}

var validAgentModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

// Test-injectable hooks for deterministic CLI unit testing.
var (
	lookPathAgent    = exec.LookPath
	runOmarchyHelper = defaultRunOmarchyHelper
	runAgentProcess  = defaultRunAgentProcess
	resolveOmamoxBin = defaultResolveOmamoxBin
)

func defaultRunOmarchyHelper(name string, args ...string) string {
	var binPath string
	if omarchyPath := strings.TrimSpace(os.Getenv("OMARCHY_PATH")); omarchyPath != "" {
		cand := filepath.Join(omarchyPath, "bin", name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			binPath = cand
		}
	}
	if binPath == "" {
		if p, err := exec.LookPath(name); err == nil {
			binPath = p
		}
	}
	if binPath == "" {
		return ""
	}
	out, err := exec.Command(binPath, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func defaultResolveOmamoxBin() string {
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			return resolved
		}
		return exe
	}
	return "omamox"
}

func defaultRunAgentProcess(ctx context.Context, bin string, args []string, extraEnv map[string]string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if len(extraEnv) > 0 {
		env := append([]string(nil), os.Environ()...)
		for k, v := range extraEnv {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

func piAgentDir() string {
	if d := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pi", "agent")
}

func hasPiConfigured() bool {
	for _, k := range piProviderEnvVars {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	dir := piAgentDir()
	if dir == "" {
		return false
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "auth.json")); err == nil {
		var auth map[string]any
		if json.Unmarshal(raw, &auth) == nil {
			for _, v := range auth {
				switch tv := v.(type) {
				case string:
					if strings.TrimSpace(tv) != "" {
						return true
					}
				case map[string]any:
					if len(tv) > 0 {
						return true
					}
				}
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "models.json")); err == nil {
		var cfg struct {
			Providers map[string]any `json:"providers"`
		}
		if json.Unmarshal(raw, &cfg) == nil && len(cfg.Providers) > 0 {
			return true
		}
	}
	return false
}

func omarchyStateDir() string {
	if s := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); s != "" {
		return s
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state")
}

func hasLocalModelAvailable() bool {
	stateDir := omarchyStateDir()
	checkStatus := func(raw []byte) bool {
		var st struct {
			Models map[string]struct {
				Kind string `json:"kind"`
				Unit string `json:"unit"`
			} `json:"models"`
		}
		if json.Unmarshal(raw, &st) != nil {
			return false
		}
		for id, info := range st.Models {
			if validAgentModelRe.MatchString(id) &&
				(info.Kind == "" || info.Kind == "text") &&
				info.Unit != "installing" && info.Unit != "removing" {
				return true
			}
		}
		return false
	}

	if stateDir != "" {
		localDir := filepath.Join(stateDir, "omarchy", "agent-local")
		if raw, err := os.ReadFile(filepath.Join(localDir, "status.json")); err == nil && checkStatus(raw) {
			return true
		}
		if raw, err := os.ReadFile(filepath.Join(localDir, "network.json")); err == nil {
			var netSt struct {
				Models map[string]struct {
					Kind    string `json:"kind"`
					Paired  bool   `json:"paired"`
					Unit    string `json:"unit"`
					Offline bool   `json:"offline"`
				} `json:"models"`
			}
			if json.Unmarshal(raw, &netSt) == nil {
				for id, info := range netSt.Models {
					if validAgentModelRe.MatchString(id) && strings.Contains(id, "/") &&
						(info.Kind == "" || info.Kind == "text") &&
						info.Paired && info.Unit == "active" && !info.Offline {
						return true
					}
				}
			}
		}
	}
	if out := runOmarchyHelper("omarchy-models", "status", "--json"); out != "" {
		return checkStatus([]byte(out))
	}
	return false
}

// discoverOmarchyAgents detects installed/configured Omarchy coding agents and marks the default.
func discoverOmarchyAgents() []DetectedAgent {
	agents := make([]DetectedAgent, 0, len(supportedAgentSpecs)+1)
	piInstalled := false
	for _, spec := range supportedAgentSpecs {
		if _, err := lookPathAgent(spec.bin); err != nil {
			continue
		}
		if spec.id == "pi" {
			piInstalled = true
			if !hasPiConfigured() {
				continue
			}
		}
		agents = append(agents, DetectedAgent{
			ID:    spec.id,
			Label: spec.label,
			Bin:   spec.bin,
		})
	}
	if piInstalled && hasLocalModelAvailable() {
		agents = append(agents, DetectedAgent{
			ID:    "local",
			Label: "Local Model",
			Bin:   "pi",
		})
	}

	defID := strings.ToLower(strings.TrimSpace(runOmarchyHelper("omarchy-default-agent")))
	marked := false
	if defID != "" {
		for i := range agents {
			if agents[i].ID == defID {
				agents[i].Default = true
				marked = true
				break
			}
		}
	}
	if !marked && len(agents) > 0 {
		agents[0].Default = true
	}
	return agents
}

func cmdAgent(cfg config.Config, globalHost, addrOverride, tokenOverride string, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: omamox agent ls [--json] | omamox agent <vm> [--agent <id>] [--model <model>] [prompt...]")
	}
	if args[0] == "ls" || args[0] == "list" {
		fs := flag.NewFlagSet("agent ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		agents := discoverOmarchyAgents()
		if *asJSON {
			return printJSON(agents)
		}
		if len(agents) == 0 {
			fmt.Println("No Omarchy coding agents detected in PATH (install claude, codex, agy, opencode, or pi).")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "ID\tNAME\tBINARY\tDEFAULT")
		for _, a := range agents {
			def := ""
			if a.Default {
				def = "*"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.ID, a.Label, a.Bin, def)
		}
		return tw.Flush()
	}

	before, afterDash, hasDash := splitDoubleDash(args)
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	agentFlag := fs.String("agent", "", "Coding agent ID: agy, claude, codex, opencode, pi, or local")
	modelFlag := fs.String("model", "", "Optional model ID override")
	if err := parseFlags(fs, before); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox agent <vm> [--agent <id>] [--model <model>] [prompt...]")
	}

	vmName := strings.TrimSpace(fs.Arg(0))
	promptParts := fs.Args()[1:]
	if hasDash {
		promptParts = append(promptParts, afterDash...)
	}
	prompt := strings.TrimSpace(strings.Join(promptParts, " "))

	modelID := strings.TrimSpace(*modelFlag)
	if modelID != "" && !validAgentModelRe.MatchString(modelID) {
		return fmt.Errorf("invalid --model %q", modelID)
	}

	effectiveAddr, effectiveToken, isRemote, err := resolveTargetHost(globalHost, addrOverride, tokenOverride)
	if err != nil {
		return err
	}
	client := api.NewClientWithToken(cfg, effectiveAddr, effectiveToken)
	vm, err := client.GetVM(vmName)
	if err != nil {
		return err
	}

	agentID := strings.ToLower(strings.TrimSpace(*agentFlag))
	if agentID == "" {
		agents := discoverOmarchyAgents()
		for _, a := range agents {
			if a.Default {
				agentID = a.ID
				break
			}
		}
		if agentID == "" {
			return errors.New("no Omarchy coding agents detected in PATH (install claude, codex, agy, opencode, or pi, or pass --agent <id>)")
		}
	}

	bin, cliArgs, extraEnv, cleanup, err := buildAgentInvocation(agentID, modelID, vm, prompt, effectiveAddr, effectiveToken, isRemote)
	if err != nil {
		return err
	}
	defer cleanup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runAgentProcess(ctx, bin, cliArgs, extraEnv)
}

func buildVMContextPrompt(vm *model.VM, hasMCP bool, effectiveAddr string, isRemote bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are driving Omamox VM %q (state=%s, mode=%s", vm.Name, vm.State, vmMode(vm))
	if vm.Windows {
		b.WriteString(", os=windows")
	} else {
		b.WriteString(", os=linux")
	}
	if vm.Username != "" {
		fmt.Fprintf(&b, ", user=%s", vm.Username)
	}
	if vm.TailscaleDNS != "" {
		fmt.Fprintf(&b, ", tailscale=%s", vm.TailscaleDNS)
	} else if vm.TailscaleIP != "" {
		fmt.Fprintf(&b, ", tailscale=%s", vm.TailscaleIP)
	}
	b.WriteString(").\n")

	if hasMCP {
		fmt.Fprintf(&b, "An Omamox MCP server is attached and pre-scoped to active VM %q. ", vm.Name)
		b.WriteString("Use its tools (vm_exec, vm_screenshot, vm_mouse, vm_type, vm_send_keys, vm_wait, vm_logs, vm_file_read, vm_file_write, vm_snapshot_create, vm_snapshot_restore, vm_record_start/stop) to inspect and control the VM directly.\n")
	} else {
		prefix := "omamox"
		if isRemote && effectiveAddr != "" {
			prefix = fmt.Sprintf("omamox --addr %s", effectiveAddr)
		}
		fmt.Fprintf(&b, "Use the Omamox CLI to inspect and control %q:\n", vm.Name)
		fmt.Fprintf(&b, "- %s exec %s -- <cmd...>\n", prefix, vm.Name)
		fmt.Fprintf(&b, "- %s screenshot %s --out /tmp/%s.png\n", prefix, vm.Name, vm.Name)
		fmt.Fprintf(&b, "- %s click %s <x> <y> / %s mouse %s <move|click|double-click|down|up|scroll|drag> ...\n", prefix, vm.Name, prefix, vm.Name)
		fmt.Fprintf(&b, "- %s type %s <text> / %s send-key %s <keys...>\n", prefix, vm.Name, prefix, vm.Name)
		fmt.Fprintf(&b, "- %s wait %s [--for agent|running|ssh] / %s logs %s\n", prefix, vm.Name, prefix, vm.Name)
		fmt.Fprintf(&b, "- %s file read %s <path> / %s file write %s <path> --from <local>\n", prefix, vm.Name, prefix, vm.Name)
		fmt.Fprintf(&b, "- %s snap create|restore %s <name> / %s record start|stop %s\n", prefix, vm.Name, prefix, vm.Name)
	}
	return strings.TrimSpace(b.String())
}

func buildMCPArgsForVM(vmName, effectiveAddr, effectiveToken string, isRemote bool) []string {
	var args []string
	if isRemote && strings.TrimSpace(effectiveAddr) != "" {
		args = append(args, "--addr", strings.TrimSpace(effectiveAddr))
		if strings.TrimSpace(effectiveToken) != "" {
			args = append(args, "--token", strings.TrimSpace(effectiveToken))
		}
	}
	args = append(args, "mcp", "--vm", vmName)
	return args
}

func buildAgentInvocation(agentID, modelID string, vm *model.VM, prompt, effectiveAddr, effectiveToken string, isRemote bool) (bin string, args []string, extraEnv map[string]string, cleanup func(), err error) {
	cleanup = func() {}
	extraEnv = map[string]string{}

	requiredBin := agentID
	if agentID == "local" {
		requiredBin = "pi"
	}
	switch agentID {
	case "agy", "claude", "codex", "opencode", "pi", "local":
	default:
		return "", nil, nil, cleanup, fmt.Errorf("unsupported agent %q (expected agy, claude, codex, opencode, pi, or local)", agentID)
	}

	resolvedBin, err := lookPathAgent(requiredBin)
	if err != nil {
		return "", nil, nil, cleanup, fmt.Errorf("agent binary %q not found in PATH: %w", requiredBin, err)
	}

	omamoxBin := resolveOmamoxBin()
	mcpArgs := buildMCPArgsForVM(vm.Name, effectiveAddr, effectiveToken, isRemote)
	hasPrompt := strings.TrimSpace(prompt) != ""

	switch agentID {
	case "claude":
		if acct := runOmarchyHelper("omarchy-agent-account-home", "claude"); acct != "" {
			extraEnv["CLAUDE_CONFIG_DIR"] = acct
		}
		mcpPayload := map[string]any{
			"mcpServers": map[string]any{
				"omamox": map[string]any{
					"command": omamoxBin,
					"args":    mcpArgs,
				},
			},
		}
		raw, merr := json.Marshal(mcpPayload)
		if merr != nil {
			return "", nil, nil, cleanup, merr
		}
		tmpFile, terr := os.CreateTemp("", "omamox-mcp-*.json")
		if terr != nil {
			return "", nil, nil, cleanup, fmt.Errorf("create temp mcp config: %w", terr)
		}
		tmpPath := tmpFile.Name()
		_ = os.Chmod(tmpPath, 0o600)
		if _, werr := tmpFile.Write(raw); werr != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return "", nil, nil, cleanup, werr
		}
		_ = tmpFile.Close()
		cleanup = func() { _ = os.Remove(tmpPath) }

		vmCtx := buildVMContextPrompt(vm, true, effectiveAddr, isRemote)
		args = []string{"--mcp-config", tmpPath, "--append-system-prompt", vmCtx}
		if modelID != "" {
			args = append(args, "--model", modelID)
		}
		if hasPrompt {
			args = append(args, "--permission-mode", "auto", "--print", "--", prompt)
		}
		return resolvedBin, args, extraEnv, cleanup, nil

	case "codex":
		if acct := runOmarchyHelper("omarchy-agent-account-home", "codex"); acct != "" {
			extraEnv["CODEX_HOME"] = acct
		}
		cmdVal, _ := json.Marshal(omamoxBin)
		argsVal, _ := json.Marshal(mcpArgs)
		mcpFlags := []string{
			"-c", "mcp_servers.omamox.command=" + string(cmdVal),
			"-c", "mcp_servers.omamox.args=" + string(argsVal),
		}
		vmCtx := buildVMContextPrompt(vm, true, effectiveAddr, isRemote)
		if hasPrompt {
			args = append([]string{"exec", "--dangerously-bypass-approvals-and-sandbox"}, mcpFlags...)
			if modelID != "" {
				args = append(args, "--model", modelID)
			}
			args = append(args, "--", vmCtx+"\n\n"+prompt)
		} else {
			args = append(args, mcpFlags...)
			if modelID != "" {
				args = append(args, "--model", modelID)
			}
			args = append(args, vmCtx)
		}
		return resolvedBin, args, extraEnv, cleanup, nil

	case "agy":
		vmCtx := buildVMContextPrompt(vm, false, effectiveAddr, isRemote)
		if hasPrompt {
			args = []string{"--dangerously-skip-permissions", "--print", vmCtx + "\n\n" + prompt}
			if modelID != "" {
				args = append(args, "--model", modelID)
			}
		} else if modelID != "" {
			args = []string{"--model", modelID}
		}
		return resolvedBin, args, extraEnv, cleanup, nil

	case "opencode":
		vmCtx := buildVMContextPrompt(vm, false, effectiveAddr, isRemote)
		if hasPrompt {
			args = []string{"run"}
			if modelID != "" {
				args = append(args, "--model", modelID)
			}
			args = append(args, vmCtx+"\n\n"+prompt)
		} else if modelID != "" {
			args = []string{"--model", modelID}
		}
		return resolvedBin, args, extraEnv, cleanup, nil

	case "pi", "local":
		vmCtx := buildVMContextPrompt(vm, false, effectiveAddr, isRemote)
		if agentID == "local" {
			overlayArgs := []string{"overlay", "pi"}
			if modelID != "" {
				overlayArgs = append(overlayArgs, modelID)
			}
			out := runOmarchyHelper("omarchy-models", overlayArgs...)
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) != 3 || strings.TrimSpace(lines[0]) == "" {
				return "", nil, nil, cleanup, errors.New("failed to resolve local model overlay via omarchy-models overlay pi")
			}
			args = append(args, "--extension", strings.TrimSpace(lines[0]), "--provider", strings.TrimSpace(lines[1]), "--model", strings.TrimSpace(lines[2]))
		} else if modelID != "" {
			args = append(args, "--model", modelID)
		}
		if hasPrompt {
			args = append(args, "--print", vmCtx+"\n\n"+prompt)
		}
		return resolvedBin, args, extraEnv, cleanup, nil
	}

	return "", nil, nil, cleanup, fmt.Errorf("unsupported agent %q", agentID)
}
