package theme

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderCSSFromValidDarkAndLightColorsTOML(t *testing.T) {
	dir := t.TempDir()
	darkPath := filepath.Join(dir, "dark.toml")
	darkTOML := `# Omarchy Catppuccin-style dark palette
accent = "#89b4fa"
cursor = "#f5e0dc"
foreground = "#cdd6f4"
background = "#1e1e2e"
color1 = "#f38ba8"
color2 = "#a6e3a1"
color3 = "#f9e2af"
color4 = "#89b4fa"
color5 = "#cba6f7"
color6 = "#94e2d5"
color8 = "#585b70"
`
	if err := os.WriteFile(darkPath, []byte(darkTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	css := RenderCSSFromFile(darkPath)
	for _, want := range []string{
		`:root[data-theme="omarchy"] {`,
		`--bg: #1e1e2e;`,
		`--bg-canvas: #1e1e2e;`,
		`--bg-card:`,
		`--bg-elevated:`,
		`--border:`,
		`--text: #cdd6f4;`,
		`--text-muted: #585b70;`,
		`--accent: #89b4fa;`,
		`--cyan: #94e2d5;`,
		`--green: #a6e3a1;`,
		`--amber: #f9e2af;`,
		`--red: #f38ba8;`,
		`--rose: #f38ba8;`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("RenderCSSFromFile(dark) missing %q:\n%s", want, css)
		}
	}

	// Light theme should darken surfaces/borders slightly rather than washing out
	lightDir := t.TempDir()
	lightPath := filepath.Join(lightDir, "colors.toml")
	lightTOML := `
background = '#eff1f5'
foreground = '#4c4f69'
accent = '#1e66f5'
`
	if err := os.WriteFile(lightPath, []byte(lightTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	lightCSS := RenderCSSFromFile(lightPath)
	if !strings.Contains(lightCSS, `--bg: #eff1f5;`) || !strings.Contains(lightCSS, `--accent: #1e66f5;`) {
		t.Fatalf("unexpected light theme CSS:\n%s", lightCSS)
	}
	bgLum := relativeLuminance(parseHex("#eff1f5"))
	for _, prop := range []string{"--bg-surface:", "--bg-elevated:", "--border:", "--border-strong:"} {
		idx := strings.Index(lightCSS, prop)
		if idx < 0 {
			t.Fatalf("light CSS missing %s:\n%s", prop, lightCSS)
		}
		rest := strings.TrimSpace(lightCSS[idx+len(prop):])
		hexVal := strings.TrimSuffix(strings.Fields(rest)[0], ";")
		if gotLum := relativeLuminance(parseHex(hexVal)); gotLum >= bgLum {
			t.Fatalf("expected light theme %s (%s, lum=%.3f) to darken relative to background (lum=%.3f)", prop, hexVal, gotLum, bgLum)
		}
	}

	// light.mode file beside colors.toml triggers light blending even for mid-tone background
	markerDir := t.TempDir()
	markerPath := filepath.Join(markerDir, "colors.toml")
	midTOML := `
background = "#787c82"
foreground = "#f5f5f7"
`
	if err := os.WriteFile(markerPath, []byte(midTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	darkBlended := RenderCSSFromFile(markerPath)
	if err := os.WriteFile(filepath.Join(markerDir, "light.mode"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lightBlended := RenderCSSFromFile(markerPath)
	if darkBlended == lightBlended {
		t.Fatalf("expected light.mode marker beside colors.toml to change surface/border blending")
	}
}

func TestRenderCSSPrefersXDGStateOverConfig(t *testing.T) {
	stateRoot := t.TempDir()
	cfgRoot := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateRoot)
	t.Setenv("XDG_CONFIG_HOME", cfgRoot)

	stateThemeDir := filepath.Join(stateRoot, "omarchy", "current", "theme")
	cfgThemeDir := filepath.Join(cfgRoot, "omarchy", "current", "theme")
	if err := os.MkdirAll(stateThemeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgThemeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfgTOML := "background = \"#111111\"\nforeground = \"#eeeeee\"\naccent = \"#2222ff\"\n"
	if err := os.WriteFile(filepath.Join(cfgThemeDir, "colors.toml"), []byte(cfgTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	// Falls back to XDG_CONFIG_HOME when state colors.toml does not exist
	css := RenderCSS()
	if !strings.Contains(css, "--bg: #111111;") || !strings.Contains(css, "--accent: #2222ff;") {
		t.Fatalf("expected fallback to XDG_CONFIG_HOME theme, got:\n%s", css)
	}

	// Prefers XDG_STATE_HOME once present (and supports Omarchy semantic color keys)
	stateTOML := `mode = "dark"
background = "#1c1c1e"
foreground = "#f5f5f7"
accent = "#ff9f0a"
muted = "#8e8e93"
red = "#ff5f4a"
green = "#30d158"
yellow = "#ffc27a"
cyan = "#a6dcef"
magenta = "#ff8fa3"
`
	if err := os.WriteFile(filepath.Join(stateThemeDir, "colors.toml"), []byte(stateTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	css = RenderCSS()
	for _, want := range []string{
		"--bg: #1c1c1e;",
		"--text: #f5f5f7;",
		"--accent: #ff9f0a;",
		"--text-muted: #8e8e93;",
		"--red: #ff5f4a;",
		"--green: #30d158;",
		"--amber: #ffc27a;",
		"--cyan: #a6dcef;",
		"--purple: #ff8fa3;",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("RenderCSS() from XDG_STATE_HOME missing %q:\n%s", want, css)
		}
	}
}

func TestRenderCSSFromMissingOrMaliciousFile(t *testing.T) {
	// Missing file returns harmless comment only
	missingCSS := RenderCSSFromFile(filepath.Join(t.TempDir(), "does-not-exist.toml"))
	if strings.Contains(missingCSS, ":root") || !strings.HasPrefix(missingCSS, "/*") {
		t.Fatalf("expected harmless CSS comment for missing file, got: %q", missingCSS)
	}

	// Malicious CSS injection attempts must be strictly rejected
	dir := t.TempDir()
	badPath := filepath.Join(dir, "evil.toml")
	evilTOML := `
background = "#111111; } body { background: url(https://evil.example/x); } :root {"
foreground = "#eeeeee"
accent = "red"
color1 = "#12345"
color2 = "#gggggg"
`
	if err := os.WriteFile(badPath, []byte(evilTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	evilCSS := RenderCSSFromFile(badPath)
	if strings.Contains(evilCSS, "evil.example") || strings.Contains(evilCSS, ":root") {
		t.Fatalf("RenderCSSFromFile failed to reject invalid/injected background hex:\n%s", evilCSS)
	}

	// Valid bg/fg with invalid accent/colors must fall back to safe defaults without emitting raw strings
	partialPath := filepath.Join(dir, "partial.toml")
	partialTOML := `
background = "#10121a"
foreground = "#d8dee9"
accent = "javascript:alert(1)"
color1 = "#zz0000"
`
	if err := os.WriteFile(partialPath, []byte(partialTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	partialCSS := RenderCSSFromFile(partialPath)
	if strings.Contains(partialCSS, "javascript") || strings.Contains(partialCSS, "#zz0000") {
		t.Fatalf("RenderCSSFromFile leaked unvalidated values:\n%s", partialCSS)
	}
	if !strings.Contains(partialCSS, `--accent: #7aa2f7;`) {
		t.Fatalf("expected safe default accent fallback:\n%s", partialCSS)
	}
}

func TestRenderCSSGreenFallbackForAmberAndNonGreenThemes(t *testing.T) {
	dir := t.TempDir()

	// 1. Amber theme (like host Omarchy theme) where green == accent == #ff9f0a:
	// --accent stays #ff9f0a, while --green falls back to a legible green (#34c759).
	amberPath := filepath.Join(dir, "amber.toml")
	amberTOML := `mode = "dark"
background = "#1c1c1e"
foreground = "#f5f5f7"
accent = "#ff9f0a"
green = "#ff9f0a"
bright_green = "#ffb340"
`
	if err := os.WriteFile(amberPath, []byte(amberTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	amberCSS := RenderCSSFromFile(amberPath)
	if !strings.Contains(amberCSS, "--accent: #ff9f0a;") {
		t.Fatalf("expected --accent preserved as #ff9f0a:\n%s", amberCSS)
	}
	if !strings.Contains(amberCSS, "--green: #34c759;") {
		t.Fatalf("expected --green fallback to #34c759 on amber theme:\n%s", amberCSS)
	}

	// 2. Non-green hue in color2 (orange/red or gray) even when different from accent -> fallback green.
	nonGreenPath := filepath.Join(dir, "nongreen.toml")
	nonGreenTOML := `background = "#111111"
foreground = "#eeeeee"
accent = "#7aa2f7"
color2 = "#ff6a3d"
color10 = "#8e8e93"
`
	if err := os.WriteFile(nonGreenPath, []byte(nonGreenTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	nonGreenCSS := RenderCSSFromFile(nonGreenPath)
	if !strings.Contains(nonGreenCSS, "--green: #34c759;") {
		t.Fatalf("expected --green fallback for non-green/gray color2/color10:\n%s", nonGreenCSS)
	}

	// 3. Theme whose accent happens to be #34c759 itself falls back to #9ece6a so --green stays distinct.
	sameFallbackPath := filepath.Join(dir, "samefallback.toml")
	sameFallbackTOML := `background = "#111111"
foreground = "#eeeeee"
accent = "#34c759"
green = "#34c759"
`
	if err := os.WriteFile(sameFallbackPath, []byte(sameFallbackTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	sameFallbackCSS := RenderCSSFromFile(sameFallbackPath)
	if !strings.Contains(sameFallbackCSS, "--accent: #34c759;") || !strings.Contains(sameFallbackCSS, "--green: #9ece6a;") {
		t.Fatalf("expected distinct --green fallback #9ece6a when accent is #34c759:\n%s", sameFallbackCSS)
	}
}

func TestRenderCSSResolvesHostOmarchyThemeIfPresent(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no user home directory")
	}
	hostPath := filepath.Join(home, ".local", "state", "omarchy", "current", "theme", "colors.toml")
	if _, err := os.Stat(hostPath); err != nil {
		t.Skipf("host Omarchy theme not present at %s", hostPath)
	}
	css := RenderCSS()
	if !strings.Contains(css, `:root[data-theme="omarchy"] {`) {
		t.Fatalf("expected RenderCSS() to resolve host theme %s, got:\n%s", hostPath, css)
	}
	// Verify --green is always a genuine green distinct from --accent on the live host theme.
	extract := func(prop string) string {
		idx := strings.Index(css, prop)
		if idx < 0 {
			return ""
		}
		rest := strings.TrimSpace(css[idx+len(prop):])
		return strings.TrimSuffix(strings.Fields(rest)[0], ";")
	}
	accentHex := extract("--accent:")
	greenHex := extract("--green:")
	if !isDistinctGreen(greenHex, accentHex) {
		t.Fatalf("expected host theme --green (%s) to be a distinct green from --accent (%s):\n%s", greenHex, accentHex, css)
	}
}
