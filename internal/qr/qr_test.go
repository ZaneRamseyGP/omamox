package qr

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func TestRenderSVGAndMatrixStructure(t *testing.T) {
	// 1. Short URL -> Version 1 (21x21 + 8 quiet = 29)
	svg1, err := RenderSVG("https://a.co")
	if err != nil {
		t.Fatalf("RenderSVG(short): %v", err)
	}
	for _, want := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"`,
		`viewBox="0 0 29 29"`,
		`shape-rendering="crispEdges"`,
		`<rect width="29" height="29" fill="#ffffff"/>`,
		`<path d="`,
		`</svg>`,
	} {
		if !strings.Contains(svg1, want) {
			t.Fatalf("V1 SVG missing %q:\n%s", want, svg1)
		}
	}

	// 2. Realistic Tailscale Serve + 64-hex unlock URLs (V6 up to 106 bytes, V7 up to 122 bytes)
	unlockURL := "https://mbu-a2.tail32f559.ts.net/#unlock=" + strings.Repeat("a1b2c3d4", 8)                           // 105 bytes -> V6
	longUnlockURL := "https://workstation-01.tail32f559.ts.net/#unlock=" + strings.Repeat("01234567", 8) + "&v=12345" // 121 bytes -> V7
	for _, tc := range []struct {
		url string
		ver int
	}{
		{unlockURL, 6},
		{longUnlockURL, 7},
	} {
		m, err := encode(tc.url)
		if err != nil {
			t.Fatalf("encode(%d chars): %v", len(tc.url), err)
		}
		if m.version != tc.ver {
			t.Fatalf("expected Version %d for %d-byte URL, got Version %d", tc.ver, len(tc.url), m.version)
		}
		svg, err := RenderSVG(tc.url)
		if err != nil {
			t.Fatalf("RenderSVG(%d chars): %v", len(tc.url), err)
		}
		wantVB := fmt.Sprintf(`viewBox="0 0 %d %d"`, m.size+8, m.size+8)
		if !strings.Contains(svg, wantVB) {
			t.Fatalf("expected %s in SVG", wantVB)
		}
	}

	// 3. Max supported capacity (Version 12: 287 bytes) succeeds; 288 bytes and empty fail
	maxPayload := strings.Repeat("x", 287)
	m12, err := encode(maxPayload)
	if err != nil {
		t.Fatalf("encode(287 bytes): %v", err)
	}
	if m12.version != 12 || m12.size != 65 {
		t.Fatalf("expected Version 12 (size 65), got v%d size %d", m12.version, m12.size)
	}
	if _, err := RenderSVG(""); err == nil {
		t.Fatalf("expected error for empty QR text")
	}
	if _, err := RenderSVG(strings.Repeat("x", 288)); err == nil {
		t.Fatalf("expected error for oversized QR text (288 bytes)")
	}
}

func TestQRFinderTimingVersionAndRoundTripDecode(t *testing.T) {
	cases := []struct {
		name string
		text string
		ver  int
	}{
		{"v1", "omamox", 1},
		{"v2", "http://127.0.0.1:8090/", 2},
		{"v5", "https://host.ts.net/#unlock=" + strings.Repeat("ab", 20), 5},
		{"v6", "https://mbu-a2.tail32f559.ts.net/#unlock=" + strings.Repeat("a1b2c3d4", 8), 6},
		{"v7", "https://workstation-01.tail32f559.ts.net/#unlock=" + strings.Repeat("01234567", 8) + "&v=12345", 7},
		{"v10", strings.Repeat("0123456789", 20), 10}, // exercises 16-bit byte length indicator & 2 block groups
		{"v12", strings.Repeat("Z", 287), 12},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := encode(tc.text)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if m.version != tc.ver {
				t.Fatalf("version = %d, want %d", m.version, tc.ver)
			}

			// Verify 7x7 finder patterns at all 3 corners
			for _, corner := range [][2]int{{0, 0}, {0, m.size - 7}, {m.size - 7, 0}} {
				for dr := 0; dr < 7; dr++ {
					for dc := 0; dc < 7; dc++ {
						wantDark := dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4)
						if got := m.at(corner[0]+dr, corner[1]+dc); got != wantDark {
							t.Fatalf("finder (%d,%d)+(%d,%d) = %v, want %v", corner[0], corner[1], dr, dc, got, wantDark)
						}
					}
				}
			}

			// Verify fixed dark module at (size-8, 8)
			if !m.at(m.size-8, 8) {
				t.Fatalf("fixed dark module at (%d, 8) is light", m.size-8)
			}

			// Verify timing patterns on row 6 and col 6
			for i := 8; i < m.size-8; i++ {
				want := i%2 == 0
				if m.at(6, i) != want || m.at(i, 6) != want {
					t.Fatalf("timing pattern mismatch at index %d", i)
				}
			}

			// Verify both format info copies are identical and extract mask
			mask := verifyFormatCopiesAndGetMask(t, m)

			// Verify version info copies for v >= 7
			if m.version >= 7 {
				verifyVersionInfo(t, m)
			}

			// Unmask, read interleaved codewords, verify Reed-Solomon syndromes == 0, and decode payload!
			decoded := decodeMatrixAndVerifyRS(t, m, mask)
			if decoded != tc.text {
				t.Fatalf("round-trip decode mismatch:\ngot:  %q\nwant: %q", decoded, tc.text)
			}
		})
	}
}

func verifyFormatCopiesAndGetMask(t *testing.T, m *matrix) int {
	t.Helper()
	var c1, c2 uint32
	// Read copy 1
	copy1Coords := [15][2]int{
		{8, 0}, {8, 1}, {8, 2}, {8, 3}, {8, 4}, {8, 5}, {8, 7}, {8, 8},
		{7, 8}, {5, 8}, {4, 8}, {3, 8}, {2, 8}, {1, 8}, {0, 8},
	}
	for _, p := range copy1Coords {
		c1 <<= 1
		if m.at(p[0], p[1]) {
			c1 |= 1
		}
	}
	// Read copy 2
	for i := 0; i < 7; i++ {
		c2 <<= 1
		if m.at(m.size-1-i, 8) {
			c2 |= 1
		}
	}
	for i := 0; i < 8; i++ {
		c2 <<= 1
		if m.at(8, m.size-8+i) {
			c2 |= 1
		}
	}
	if c1 != c2 {
		t.Fatalf("format info copies differ: %015b vs %015b", c1, c2)
	}
	unmasked := c1 ^ 0x5412
	eccLevel := (unmasked >> 13) & 0x3
	if eccLevel != 0 { // Level M == 00
		t.Fatalf("expected ECC level M (00), got %02b", eccLevel)
	}
	return int((unmasked >> 10) & 0x7)
}

func verifyVersionInfo(t *testing.T, m *matrix) {
	t.Helper()
	var tr, bl uint32
	for i := 0; i < 18; i++ {
		a := i / 3
		b := m.size - 11 + (i % 3)
		if m.at(a, b) {
			tr |= 1 << uint(i)
		}
		if m.at(b, a) {
			bl |= 1 << uint(i)
		}
	}
	if tr != bl {
		t.Fatalf("version info copies differ: %018b vs %018b", tr, bl)
	}
	if int(tr>>12) != m.version {
		t.Fatalf("decoded version = %d, want %d", tr>>12, m.version)
	}
}

func decodeMatrixAndVerifyRS(t *testing.T, m *matrix, mask int) string {
	t.Helper()
	spec := versionsM[m.version-1]
	unmasked := m.applyMask(mask)

	totalBlocks := spec.g1Blocks + spec.g2Blocks
	totalCW := spec.totalData + totalBlocks*spec.eccPerBlock
	cw := make([]byte, totalCW)
	bitIdx := 0
	upward := true

	for rightCol := m.size - 1; rightCol >= 1; rightCol -= 2 {
		if rightCol == 6 {
			rightCol--
		}
		for step := 0; step < m.size; step++ {
			r := step
			if upward {
				r = m.size - 1 - step
			}
			for dx := 0; dx < 2; dx++ {
				c := rightCol - dx
				idx := r*m.size + c
				if m.function[idx] {
					continue
				}
				if bitIdx < totalCW*8 {
					if unmasked.modules[idx] {
						cw[bitIdx>>3] |= 1 << uint(7-(bitIdx&7))
					}
					bitIdx++
				}
			}
		}
		upward = !upward
	}

	// De-interleave blocks
	dataBlocks := make([][]byte, totalBlocks)
	eccBlocks := make([][]byte, totalBlocks)
	for i := 0; i < spec.g1Blocks; i++ {
		dataBlocks[i] = make([]byte, spec.g1Data)
		eccBlocks[i] = make([]byte, spec.eccPerBlock)
	}
	for i := 0; i < spec.g2Blocks; i++ {
		dataBlocks[spec.g1Blocks+i] = make([]byte, spec.g2Data)
		eccBlocks[spec.g1Blocks+i] = make([]byte, spec.eccPerBlock)
	}

	pos := 0
	maxDataLen := spec.g1Data
	if spec.g2Data > maxDataLen {
		maxDataLen = spec.g2Data
	}
	for i := 0; i < maxDataLen; i++ {
		for b := 0; b < totalBlocks; b++ {
			if i < len(dataBlocks[b]) {
				dataBlocks[b][i] = cw[pos]
				pos++
			}
		}
	}
	for i := 0; i < spec.eccPerBlock; i++ {
		for b := 0; b < totalBlocks; b++ {
			eccBlocks[b][i] = cw[pos]
			pos++
		}
	}

	// Verify Reed-Solomon syndromes == 0 at every generator root alpha^0..alpha^(eccLen-1)
	for b := 0; b < totalBlocks; b++ {
		poly := append(append([]byte(nil), dataBlocks[b]...), eccBlocks[b]...)
		for rootIdx := 0; rootIdx < spec.eccPerBlock; rootIdx++ {
			x := gfExp[rootIdx]
			var eval byte
			for _, coeff := range poly {
				eval = gfMul(eval, x) ^ coeff
			}
			if eval != 0 {
				t.Fatalf("block %d RS syndrome at alpha^%d = %d, want 0", b, rootIdx, eval)
			}
		}
	}

	// Reassemble data stream and decode Byte mode segment
	var stream []byte
	for _, blk := range dataBlocks {
		stream = append(stream, blk...)
	}
	readBits := func(bitOff, count int) uint32 {
		var v uint32
		for i := 0; i < count; i++ {
			idx := bitOff + i
			v <<= 1
			if (stream[idx>>3]>>uint(7-(idx&7)))&1 != 0 {
				v |= 1
			}
		}
		return v
	}
	if mode := readBits(0, 4); mode != 0b0100 {
		t.Fatalf("decoded mode = %04b, want 0100", mode)
	}
	countBits := 8
	if m.version >= 10 {
		countBits = 16
	}
	length := int(readBits(4, countBits))
	out := make([]byte, length)
	for i := 0; i < length; i++ {
		out[i] = byte(readBits(4+countBits+i*8, 8))
	}
	return string(out)
}

func TestRenderSVGDecodesWithZBar(t *testing.T) {
	rsvgBin, err1 := exec.LookPath("rsvg-convert")
	zbarBin, err2 := exec.LookPath("zbarimg")
	if err1 != nil || err2 != nil {
		t.Skip("rsvg-convert and zbarimg not both available in PATH")
	}

	urls := []struct {
		name string
		text string
	}{
		{"short", "https://a.co"},
		{"medium_unlock", "https://mbu-a2.tail32f559.ts.net/#unlock=" + strings.Repeat("a1b2c3d4", 8)},
		{"long_180b", "https://omamox-workstation-01.tail32f559.ts.net/dashboard/instances/dev-box-alpha/#unlock=" + strings.Repeat("0123456789", 9)},
		{"v10_210b", "https://omamox-workstation-01.tail32f559.ts.net/#unlock=" + strings.Repeat("abcdef0123456789", 9) + "&mode=tiny"},
	}

	for _, tc := range urls {
		t.Run(tc.name, func(t *testing.T) {
			svg, err := RenderSVG(tc.text)
			if err != nil {
				t.Fatalf("RenderSVG(%q): %v", tc.text, err)
			}
			rsvg := exec.Command(rsvgBin, "-w", "420", "-f", "png")
			rsvg.Stdin = strings.NewReader(svg)
			pngBytes, err := rsvg.Output()
			if err != nil {
				t.Fatalf("rsvg-convert failed: %v", err)
			}

			zbar := exec.Command(zbarBin, "--raw", "-q", "-")
			zbar.Stdin = strings.NewReader(string(pngBytes))
			decodedRaw, err := zbar.Output()
			if err != nil {
				t.Fatalf("zbarimg failed to decode rendered QR (%d bytes): %v", len(tc.text), err)
			}
			got := strings.TrimRight(string(decodedRaw), "\r\n")
			if got != tc.text {
				t.Fatalf("zbarimg decode mismatch:\ngot:  %q\nwant: %q", got, tc.text)
			}
		})
	}
}
