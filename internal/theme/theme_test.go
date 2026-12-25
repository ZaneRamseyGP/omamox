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

	// Light theme should also render cleanly without errors
	lightPath := filepath.Join(dir, "light.toml")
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
