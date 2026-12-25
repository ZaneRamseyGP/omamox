package theme

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var strictHexRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

const fallbackComment = "/* Omarchy theme unavailable; using default Tokyo Night palette */\n"

// RenderCSS reads the host's active Omarchy theme colors.toml (checking
// $XDG_STATE_HOME/omarchy/current/theme/colors.toml first, then falling back
// to $XDG_CONFIG_HOME/omarchy/current/theme/colors.toml) and emits a
// :root[data-theme="omarchy"] CSS variable override stylesheet.
func RenderCSS() string {
	for _, path := range candidateThemePaths() {
		if css := RenderCSSFromFile(path); css != fallbackComment {
			return css
		}
	}
	return fallbackComment
}

func candidateThemePaths() []string {
	home, _ := os.UserHomeDir()
	var paths []string
	if stateHome := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); stateHome != "" {
		paths = append(paths, filepath.Join(stateHome, "omarchy", "current", "theme", "colors.toml"))
	} else if home != "" {
		paths = append(paths, filepath.Join(home, ".local", "state", "omarchy", "current", "theme", "colors.toml"))
	}
	if cfgHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); cfgHome != "" {
		paths = append(paths, filepath.Join(cfgHome, "omarchy", "current", "theme", "colors.toml"))
	} else if home != "" {
		paths = append(paths, filepath.Join(home, ".config", "omarchy", "current", "theme", "colors.toml"))
	}
	return paths
}

// RenderCSSFromFile reads an Omarchy colors.toml file and emits a CSS override stylesheet.
// Returns a harmless CSS comment if the file is missing or lacks valid hex colors.
func RenderCSSFromFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fallbackComment
	}
	colors, mode := parseColorsTOML(string(raw))
	bg, hasBG := colors["background"]
	fg, hasFG := colors["foreground"]
	if !hasBG || !hasFG {
		return fallbackComment
	}

	bgRGB := parseHex(bg)
	fgRGB := parseHex(fg)
	_, lightModeFileErr := os.Stat(filepath.Join(filepath.Dir(path), "light.mode"))
	isLight := lightModeFileErr == nil || mode == "light" || relativeLuminance(bgRGB) > 0.5

	var bgInset, bgSurface, bgElevated, bgHover, border, borderStrong rgb
	if isLight {
		// On light themes, darken surfaces and borders gently toward black so panels remain crisp.
		bgInset = mixRGB(bgRGB, rgb{0, 0, 0}, 0.08)
		bgSurface = mixRGB(bgRGB, rgb{0, 0, 0}, 0.035)
		bgElevated = mixRGB(bgRGB, rgb{0, 0, 0}, 0.065)
		bgHover = mixRGB(bgRGB, rgb{0, 0, 0}, 0.10)
		border = mixRGB(bgRGB, rgb{0, 0, 0}, 0.15)
		borderStrong = mixRGB(bgRGB, rgb{0, 0, 0}, 0.26)
	} else {
		bgInset = mixRGB(bgRGB, rgb{0, 0, 0}, 0.20)
		bgSurface = mixRGB(bgRGB, fgRGB, 0.045)
		bgElevated = mixRGB(bgRGB, fgRGB, 0.085)
		bgHover = mixRGB(bgRGB, fgRGB, 0.13)
		border = mixRGB(bgRGB, fgRGB, 0.15)
		borderStrong = mixRGB(bgRGB, fgRGB, 0.26)
	}

	strongTarget := rgb{255, 255, 255}
	if isLight {
		strongTarget = rgb{0, 0, 0}
	}
	textStrong := mixRGB(fgRGB, strongTarget, 0.25)
	textSecondary := mixRGB(fgRGB, bgRGB, 0.28)
	textMuted := mixRGB(fgRGB, bgRGB, 0.48)
	for _, key := range []string{"muted", "color8"} {
		if c, ok := colors[key]; ok {
			cRGB := parseHex(c)
			if math.Abs(relativeLuminance(cRGB)-relativeLuminance(bgRGB)) > 0.04 {
				textMuted = cRGB
				break
			}
		}
	}

	accent := pickColor(colors, []string{"accent", "blue", "color4", "color12"}, "#7aa2f7")
	cyan := pickColor(colors, []string{"cyan", "color6", "color14"}, "#2ac3de")
	green := pickGreenColor(colors, accent)
	amber := pickColor(colors, []string{"yellow", "orange", "color3", "color11"}, "#e0af68")
	red := pickColor(colors, []string{"red", "color1", "color9"}, "#f7768e")
	purple := pickColor(colors, []string{"magenta", "color5", "color13"}, "#bb9af7")

	accentRGB := parseHex(accent)
	cyanRGB := parseHex(cyan)
	greenRGB := parseHex(green)
	amberRGB := parseHex(amber)
	redRGB := parseHex(red)
	purpleRGB := parseHex(purple)

	var b strings.Builder
	b.WriteString("/* Live Omarchy Theme Override */\n")
	b.WriteString(":root[data-theme=\"omarchy\"] {\n")
	fmt.Fprintf(&b, "  --bg: %s;\n", bg)
	fmt.Fprintf(&b, "  --bg-canvas: %s;\n", bg)
	fmt.Fprintf(&b, "  --bg-card: %s;\n", formatHex(bgSurface))
	fmt.Fprintf(&b, "  --bg-surface: %s;\n", formatHex(bgSurface))
	fmt.Fprintf(&b, "  --bg-elevated: %s;\n", formatHex(bgElevated))
	fmt.Fprintf(&b, "  --bg-inset: %s;\n", formatHex(bgInset))
	fmt.Fprintf(&b, "  --bg-hover: %s;\n", formatHex(bgHover))
	fmt.Fprintf(&b, "  --border: %s;\n", formatHex(border))
	fmt.Fprintf(&b, "  --border-strong: %s;\n", formatHex(borderStrong))
	fmt.Fprintf(&b, "  --text: %s;\n", fg)
	fmt.Fprintf(&b, "  --text-primary: %s;\n", fg)
	fmt.Fprintf(&b, "  --text-strong: %s;\n", formatHex(textStrong))
	fmt.Fprintf(&b, "  --text-secondary: %s;\n", formatHex(textSecondary))
	fmt.Fprintf(&b, "  --text-muted: %s;\n", formatHex(textMuted))
	fmt.Fprintf(&b, "  --accent: %s;\n", accent)
	fmt.Fprintf(&b, "  --accent-dim: rgba(%d, %d, %d, 0.14);\n", accentRGB.r, accentRGB.g, accentRGB.b)
	fmt.Fprintf(&b, "  --cyan: %s;\n", cyan)
	fmt.Fprintf(&b, "  --cyan-dim: rgba(%d, %d, %d, 0.14);\n", cyanRGB.r, cyanRGB.g, cyanRGB.b)
	fmt.Fprintf(&b, "  --green: %s;\n", green)
	fmt.Fprintf(&b, "  --green-dim: rgba(%d, %d, %d, 0.14);\n", greenRGB.r, greenRGB.g, greenRGB.b)
	fmt.Fprintf(&b, "  --amber: %s;\n", amber)
	fmt.Fprintf(&b, "  --amber-dim: rgba(%d, %d, %d, 0.15);\n", amberRGB.r, amberRGB.g, amberRGB.b)
	fmt.Fprintf(&b, "  --red: %s;\n", red)
	fmt.Fprintf(&b, "  --rose: %s;\n", red)
	fmt.Fprintf(&b, "  --rose-dim: rgba(%d, %d, %d, 0.15);\n", redRGB.r, redRGB.g, redRGB.b)
	fmt.Fprintf(&b, "  --purple: %s;\n", purple)
	fmt.Fprintf(&b, "  --purple-dim: rgba(%d, %d, %d, 0.14);\n", purpleRGB.r, purpleRGB.g, purpleRGB.b)
	b.WriteString("}\n")
	return b.String()
}

func parseColorsTOML(content string) (map[string]string, string) {
	out := make(map[string]string)
	var mode string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') {
			quote := val[0]
			if end := strings.IndexByte(val[1:], quote); end >= 0 {
				val = strings.TrimSpace(val[1 : 1+end])
			} else {
				continue
			}
		} else if idx := strings.IndexByte(val, '#'); idx > 0 {
			val = strings.TrimSpace(val[:idx])
		}
		if key == "mode" {
			if m := strings.ToLower(val); m == "light" || m == "dark" {
				mode = m
			}
			continue
		}
		if strictHexRe.MatchString(val) {
			out[key] = strings.ToLower(val)
		}
	}
	return out, mode
}

func pickColor(colors map[string]string, keys []string, fallback string) string {
	for _, k := range keys {
		if v, ok := colors[k]; ok {
			return v
		}
	}
	return fallback
}

// pickGreenColor selects a legible green status color from the theme palette,
// falling back to a crisp green whenever the theme's green/color2 matches accent
// or has a non-green hue (e.g. amber/monochrome themes where green = #ff9f0a).
func pickGreenColor(colors map[string]string, accent string) string {
	for _, k := range []string{"green", "color2", "bright_green", "color10"} {
		if v, ok := colors[k]; ok && isDistinctGreen(v, accent) {
			return v
		}
	}
	if !strings.EqualFold("#34c759", accent) {
		return "#34c759"
	}
	return "#9ece6a"
}

func isDistinctGreen(hex, accent string) bool {
	if strings.EqualFold(hex, accent) {
		return false
	}
	h, s, _ := rgbToHSL(parseHex(hex))
	return s >= 0.15 && h >= 80 && h <= 170
}

func rgbToHSL(c rgb) (h, s, l float64) {
	r := float64(c.r) / 255.0
	g := float64(c.g) / 255.0
	b := float64(c.b) / 255.0
	maxC := max(r, max(g, b))
	minC := min(r, min(g, b))
	l = (maxC + minC) / 2.0
	d := maxC - minC
	if d == 0 {
		return 0, 0, l
	}
	s = d / (1 - math.Abs(2*l-1))
	switch maxC {
	case r:
		h = 60 * math.Mod((g-b)/d, 6)
	case g:
		h = 60 * ((b-r)/d + 2)
	default:
		h = 60 * ((r-g)/d + 4)
	}
	if h < 0 {
		h += 360
	}
	return h, s, l
}

type rgb struct {
	r, g, b uint8
}

func parseHex(hex string) rgb {
	r, _ := strconv.ParseUint(hex[1:3], 16, 8)
	g, _ := strconv.ParseUint(hex[3:5], 16, 8)
	b, _ := strconv.ParseUint(hex[5:7], 16, 8)
	return rgb{r: uint8(r), g: uint8(g), b: uint8(b)}
}

func formatHex(c rgb) string {
	return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
}

func mixRGB(a, b rgb, t float64) rgb {
	blend := func(x, y uint8) uint8 {
		v := float64(x)*(1-t) + float64(y)*t
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(math.Round(v))
	}
	return rgb{
		r: blend(a.r, b.r),
		g: blend(a.g, b.g),
		b: blend(a.b, b.b),
	}
}

func relativeLuminance(c rgb) float64 {
	return (0.2126*float64(c.r) + 0.7152*float64(c.g) + 0.0722*float64(c.b)) / 255.0
}
