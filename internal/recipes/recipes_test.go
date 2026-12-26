package recipes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omamox/internal/model"
)

func TestBuiltInsLoadCleanly(t *testing.T) {
	list, err := BuiltIns()
	if err != nil {
		t.Fatalf("BuiltIns(): %v", err)
	}
	wantNames := []string{
		"agent-sandbox",
		"docker-host",
		"omarchy-devbox",
		"pihole",
		"tailscale-exit",
	}
	if len(list) != len(wantNames) {
		t.Fatalf("expected %d built-in recipes, got %d", len(wantNames), len(list))
	}
	byName := make(map[string]*model.Recipe, len(list))
	for i, r := range list {
		if r.Name != wantNames[i] {
			t.Fatalf("built-in[%d] = %q, want %q", i, r.Name, wantNames[i])
		}
		if !r.BuiltIn {
			t.Fatalf("built-in recipe %q must have BuiltIn=true", r.Name)
		}
		if r.Title == "" || r.Description == "" || r.CloudInit == "" || r.Raw == "" {
			t.Fatalf("built-in recipe %q missing required fields: %+v", r.Name, r)
		}
		byName[r.Name] = r
	}

	if got := byName["tailscale-exit"].Preset; got != "nano" {
		t.Fatalf("tailscale-exit preset = %q, want nano", got)
	}
	if pihole := byName["pihole"]; len(pihole.Ports) != 3 {
		t.Fatalf("pihole expected 3 port forwards, got %+v", pihole.Ports)
	} else if strings.Contains(pihole.CloudInit, "pacman -Sy") || !strings.Contains(pihole.Raw, "127.0.0.1:5353") {
		t.Fatalf("pihole should avoid pacman -Sy and note 127.0.0.1:5353 loopback binding")
	}
	if dh := byName["docker-host"]; strings.Contains(dh.CloudInit, "pacman -Sy") {
		t.Fatalf("docker-host should avoid pacman -Sy")
	}
}

func TestParseAndForceLoopbackPorts(t *testing.T) {
	raw := "\xef\xbb\xbf---\r\n" +
		"name: web-stack\r\n" +
		"title: \"Web Stack\"\r\n" +
		"description: 'Nginx + API box'\r\n" +
		"category: homelab\r\n" +
		"preset: SMALL\r\n" +
		"mode: TINY\r\n" +
		"image: base\r\n" +
		"ports: 8080:80, 5353:53/udp, 0.0.0.0:9000:9000/tcp\r\n" +
		"---\r\n\r\n" +
		"Some notes with a plain code snippet first:\r\n\r\n" +
		"```\r\nignored plain block\r\n```\r\n\r\n" +
		"```sh\r\n#!/bin/sh\r\necho hello\r\n```\r\n"

	r, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if r.Name != "web-stack" || r.Title != "Web Stack" || r.Description != "Nginx + API box" ||
		r.Category != "homelab" || r.Preset != "small" || r.Mode != "tiny" || r.Image != "base" {
		t.Fatalf("unexpected parsed metadata: %+v", r)
	}
	if len(r.Ports) != 3 {
		t.Fatalf("expected 3 ports, got %+v", r.Ports)
	}
	if r.Ports[0] != (model.PortForward{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80}) {
		t.Fatalf("unexpected port[0]: %+v", r.Ports[0])
	}
	if r.Ports[1] != (model.PortForward{Protocol: "udp", HostIP: "127.0.0.1", HostPort: 5353, GuestPort: 53}) {
		t.Fatalf("unexpected port[1]: %+v", r.Ports[1])
	}
	if r.Ports[2] != (model.PortForward{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 9000, GuestPort: 9000}) {
		t.Fatalf("unexpected port[2]: %+v", r.Ports[2])
	}
	if r.CloudInit != "#!/bin/sh\necho hello\n" {
		t.Fatalf("unexpected cloud_init: %q", r.CloudInit)
	}

	sanitized, err := ForceLoopbackPorts(raw)
	if err != nil {
		t.Fatalf("ForceLoopbackPorts: %v", err)
	}
	reparsed, err := Parse(sanitized)
	if err != nil {
		t.Fatalf("Parse(ForceLoopbackPorts): %v\n%s", err, sanitized)
	}
	if len(reparsed.Ports) != 3 {
		t.Fatalf("expected 3 sanitized ports, got %+v", reparsed.Ports)
	}
	for _, pf := range reparsed.Ports {
		if pf.HostIP != "127.0.0.1" {
			t.Fatalf("expected HostIP=127.0.0.1 after ForceLoopbackPorts, got %+v", pf)
		}
	}
}

func TestParseCloudConfigAndYAMLListPorts(t *testing.T) {
	raw := `---
name: cloud-cfg-box
ports:
  - 8443:443
  - 51820:51820/udp
---

` + "```yaml\n#cloud-config\npackages:\n  - htop\n```\n"

	r, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse cloud-config: %v", err)
	}
	if r.Title != "cloud-cfg-box" {
		t.Fatalf("expected title fallback to name, got %q", r.Title)
	}
	if len(r.Ports) != 2 || r.Ports[1].Protocol != "udp" || r.Ports[1].HostPort != 51820 {
		t.Fatalf("unexpected YAML list ports: %+v", r.Ports)
	}
	if !strings.HasPrefix(r.CloudInit, "#cloud-config\n") {
		t.Fatalf("unexpected cloud_init: %q", r.CloudInit)
	}
}

func TestParseValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "missing frontmatter",
			raw:  "# Hello\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "frontmatter",
		},
		{
			name: "unterminated frontmatter",
			raw:  "---\nname: foo\n```bash\n#!/bin/bash\n```\n",
			want: "unterminated",
		},
		{
			name: "invalid name traversal",
			raw:  "---\nname: ../evil\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe name",
		},
		{
			name: "invalid preset",
			raw:  "---\nname: bad-preset\npreset: huge\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe preset",
		},
		{
			name: "invalid mode",
			raw:  "---\nname: bad-mode\nmode: server\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe mode",
		},
		{
			name: "invalid port protocol",
			raw:  "---\nname: bad-port\nports: 8080:80/sctp\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid port protocol",
		},
		{
			name: "duplicate host port",
			raw:  "---\nname: dup-port\nports: 8080:80, 8080:81\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "duplicate port forward",
		},
		{
			name: "missing code block",
			raw:  "---\nname: no-code\n---\nJust text.\n",
			want: "fenced bash, sh, or yaml",
		},
		{
			name: "missing shebang or cloud-config",
			raw:  "---\nname: bad-script\n---\n```bash\necho missing shebang\n```\n",
			want: "#cloud-config or a #! shebang",
		},
		{
			name: "nul byte",
			raw:  "---\nname: nul\n---\n```bash\n#!/bin/bash\necho \x00\n```\n",
			want: "NUL byte",
		},
		{
			name: "oversized",
			raw:  "---\nname: big\n---\n```bash\n#!/bin/bash\n" + strings.Repeat("a", maxRecipeBytes+10) + "\n```\n",
			want: "exceeds",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%s): got err=%v, want substring %q", tc.name, err, tc.want)
			}
		})
	}
}

func TestLoadAllUserOverridesAndMissingDir(t *testing.T) {
	// Non-existent user dir returns built-ins without error.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	baseList, err := LoadAll(missing)
	if err != nil {
		t.Fatalf("LoadAll missing dir: %v", err)
	}
	if len(baseList) != 5 {
		t.Fatalf("expected 5 built-ins, got %d", len(baseList))
	}

	userDir := t.TempDir()
	// Override built-in pihole + add custom recipe + hidden/non-md files ignored.
	customOverride := "---\nname: pihole\ntitle: Custom Pi-hole\npreset: medium\n---\n```bash\n#!/bin/bash\necho custom-pihole\n```\n"
	customNew := "---\nname: my-app\ntitle: My App\npreset: small\n---\n```bash\n#!/bin/bash\necho my-app\n```\n"
	if err := os.WriteFile(filepath.Join(userDir, "pihole.md"), []byte(customOverride), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "my-app.md"), []byte(customNew), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, ".ignored.md"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "notes.txt"), []byte("not a recipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Corrupt user recipe should be skipped with a warning rather than breaking LoadAll
	if err := os.WriteFile(filepath.Join(userDir, "corrupt.md"), []byte("not valid frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}

	merged, err := LoadAll(userDir)
	if err != nil {
		t.Fatalf("LoadAll user dir: %v", err)
	}
	if len(merged) != 6 {
		t.Fatalf("expected 6 merged recipes, got %d", len(merged))
	}
	var gotPihole, gotMyApp, gotDevbox *model.Recipe
	for _, r := range merged {
		switch r.Name {
		case "pihole":
			gotPihole = r
		case "my-app":
			gotMyApp = r
		case "omarchy-devbox":
			gotDevbox = r
		}
	}
	if gotPihole == nil || gotPihole.BuiltIn || gotPihole.Title != "Custom Pi-hole" || gotPihole.Preset != "medium" {
		t.Fatalf("expected user override for pihole, got %+v", gotPihole)
	}
	if gotMyApp == nil || gotMyApp.BuiltIn || gotMyApp.Title != "My App" {
		t.Fatalf("expected custom my-app recipe, got %+v", gotMyApp)
	}
	if gotDevbox == nil || !gotDevbox.BuiltIn {
		t.Fatalf("expected built-in omarchy-devbox preserved, got %+v", gotDevbox)
	}
}
