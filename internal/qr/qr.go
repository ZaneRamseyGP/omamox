package qr

import (
	"fmt"
	"strings"
)

// Pure-Go ISO/IEC 18004 QR Code encoder (Byte mode, Error Correction Level M, Versions 1..12).

type versionSpec struct {
	version       int
	size          int
	totalData     int
	eccPerBlock   int
	g1Blocks      int
	g1Data        int
	g2Blocks      int
	g2Data        int
	byteCapacity  int
	alignCenters  []int
}

// ISO/IEC 18004 Table 7 & Table 9 for Error Correction Level M (15% recovery), Versions 1..12.
var versionsM = []versionSpec{
	{version: 1, size: 21, totalData: 16, eccPerBlock: 10, g1Blocks: 1, g1Data: 16, byteCapacity: 14},
	{version: 2, size: 25, totalData: 28, eccPerBlock: 16, g1Blocks: 1, g1Data: 28, byteCapacity: 26, alignCenters: []int{6, 18}},
	{version: 3, size: 29, totalData: 44, eccPerBlock: 26, g1Blocks: 1, g1Data: 44, byteCapacity: 42, alignCenters: []int{6, 22}},
	{version: 4, size: 33, totalData: 64, eccPerBlock: 18, g1Blocks: 2, g1Data: 32, byteCapacity: 62, alignCenters: []int{6, 26}},
	{version: 5, size: 37, totalData: 86, eccPerBlock: 24, g1Blocks: 2, g1Data: 43, byteCapacity: 84, alignCenters: []int{6, 30}},
	{version: 6, size: 41, totalData: 108, eccPerBlock: 16, g1Blocks: 4, g1Data: 27, byteCapacity: 106, alignCenters: []int{6, 34}},
	{version: 7, size: 45, totalData: 124, eccPerBlock: 18, g1Blocks: 4, g1Data: 31, byteCapacity: 122, alignCenters: []int{6, 22, 38}},
	{version: 8, size: 49, totalData: 154, eccPerBlock: 22, g1Blocks: 2, g1Data: 38, g2Blocks: 2, g2Data: 39, byteCapacity: 152, alignCenters: []int{6, 24, 42}},
	{version: 9, size: 53, totalData: 182, eccPerBlock: 22, g1Blocks: 3, g1Data: 36, g2Blocks: 2, g2Data: 37, byteCapacity: 180, alignCenters: []int{6, 26, 46}},
	{version: 10, size: 57, totalData: 216, eccPerBlock: 26, g1Blocks: 4, g1Data: 43, g2Blocks: 1, g2Data: 44, byteCapacity: 213, alignCenters: []int{6, 28, 50}},
	{version: 11, size: 61, totalData: 254, eccPerBlock: 30, g1Blocks: 1, g1Data: 50, g2Blocks: 4, g2Data: 51, byteCapacity: 251, alignCenters: []int{6, 30, 54}},
	{version: 12, size: 65, totalData: 290, eccPerBlock: 22, g1Blocks: 6, g1Data: 36, g2Blocks: 2, g2Data: 37, byteCapacity: 287, alignCenters: []int{6, 32, 58}},
}

var (
	gfExp [512]byte
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func rsRemainder(data []byte, eccLen int) []byte {
	gen := []byte{1}
	for i := 0; i < eccLen; i++ {
		next := make([]byte, len(gen)+1)
		root := gfExp[i]
		for j, c := range gen {
			next[j] ^= c
			next[j+1] ^= gfMul(c, root)
		}
		gen = next
	}
	rem := make([]byte, eccLen)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[eccLen-1] = 0
		if factor != 0 {
			for j := 0; j < eccLen; j++ {
				rem[j] ^= gfMul(gen[j+1], factor)
			}
		}
	}
	return rem
}

type matrix struct {
	size     int
	version  int
	modules  []bool
	function []bool
}

func newMatrix(spec versionSpec) *matrix {
	n := spec.size * spec.size
	return &matrix{
		size:     spec.size,
		version:  spec.version,
		modules:  make([]bool, n),
		function: make([]bool, n),
	}
}

func (m *matrix) setFunc(r, c int, dark bool) {
	idx := r*m.size + c
	m.modules[idx] = dark
	m.function[idx] = true
}

func (m *matrix) at(r, c int) bool {
	return m.modules[r*m.size+c]
}

// encode produces the final masked QR module matrix for text.
func encode(text string) (*matrix, error) {
	if len(text) == 0 {
		return nil, fmt.Errorf("qr text must not be empty")
	}
	payload := []byte(text)
	var spec versionSpec
	found := false
	for _, v := range versionsM {
		if len(payload) <= v.byteCapacity {
			spec = v
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("qr text too long (%d bytes; max %d bytes)", len(payload), versionsM[len(versionsM)-1].byteCapacity)
	}

	dataCW := buildDataCodewords(payload, spec)
	finalCW := interleaveAndAddECC(dataCW, spec)

	base := newMatrix(spec)
	base.placeFunctionPatterns(spec)
	base.placeDataBits(finalCW)

	bestPenalty := int(^uint(0) >> 1)
	var best *matrix
	for mask := 0; mask < 8; mask++ {
		cand := base.applyMask(mask)
		cand.placeFormatInfo(mask)
		if spec.version >= 7 {
			cand.placeVersionInfo(spec.version)
		}
		if p := cand.penalty(); p < bestPenalty {
			bestPenalty = p
			best = cand
		}
	}
	return best, nil
}

// RenderSVG encodes text into a standards-compliant QR Code (Byte mode, ECC Level M)
// and renders it as a crisp self-contained SVG with a 4-module quiet zone.
func RenderSVG(text string) (string, error) {
	m, err := encode(text)
	if err != nil {
		return "", err
	}

	const quiet = 4
	total := m.size + 2*quiet

	var path strings.Builder
	for r := 0; r < m.size; r++ {
		c := 0
		for c < m.size {
			if !m.at(r, c) {
				c++
				continue
			}
			start := c
			for c < m.size && m.at(r, c) {
				c++
			}
			width := c - start
			fmt.Fprintf(&path, "M%d,%dh%dv1h-%dz", start+quiet, r+quiet, width, width)
		}
	}

	var svg strings.Builder
	fmt.Fprintf(&svg, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, total, total)
	fmt.Fprintf(&svg, `<rect width="%d" height="%d" fill="#ffffff"/>`, total, total)
	fmt.Fprintf(&svg, `<path d="%s" fill="#000000"/>`, path.String())
	svg.WriteString(`</svg>`)
	return svg.String(), nil
}

type bitBuffer struct {
	bytes []byte
	nbits int
}

func (bb *bitBuffer) appendBits(val uint32, count int) {
	for i := count - 1; i >= 0; i-- {
		bit := byte((val >> uint(i)) & 1)
		if bb.nbits%8 == 0 {
			bb.bytes = append(bb.bytes, 0)
		}
		if bit != 0 {
			bb.bytes[len(bb.bytes)-1] |= 1 << uint(7-(bb.nbits%8))
		}
		bb.nbits++
	}
}

func buildDataCodewords(payload []byte, spec versionSpec) []byte {
	var bb bitBuffer
	// Byte mode indicator: 0100
	bb.appendBits(0b0100, 4)
	countBits := 8
	if spec.version >= 10 {
		countBits = 16
	}
	bb.appendBits(uint32(len(payload)), countBits)
	for _, b := range payload {
		bb.appendBits(uint32(b), 8)
	}

	maxBits := spec.totalData * 8
	// Terminator (up to 4 zero bits)
	term := min(4, maxBits-bb.nbits)
	if term > 0 {
		bb.appendBits(0, term)
	}
	// Pad to next byte boundary
	if rem := bb.nbits % 8; rem != 0 {
		bb.appendBits(0, 8-rem)
	}
	// Alternating pad codewords 0xEC, 0x11
	pad := [2]byte{0xec, 0x11}
	for i := 0; len(bb.bytes) < spec.totalData; i++ {
		bb.bytes = append(bb.bytes, pad[i&1])
	}
	return bb.bytes
}

func interleaveAndAddECC(data []byte, spec versionSpec) []byte {
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, 0, totalBlocks)
	eccBlocks := make([][]byte, 0, totalBlocks)

	offset := 0
	maxDataLen := 0
	for i := 0; i < spec.g1Blocks; i++ {
		blk := data[offset : offset+spec.g1Data]
		offset += spec.g1Data
		dataBlocks = append(dataBlocks, blk)
		eccBlocks = append(eccBlocks, rsRemainder(blk, spec.eccPerBlock))
		if spec.g1Data > maxDataLen {
			maxDataLen = spec.g1Data
		}
	}
	for i := 0; i < spec.g2Blocks; i++ {
		blk := data[offset : offset+spec.g2Data]
		offset += spec.g2Data
		dataBlocks = append(dataBlocks, blk)
		eccBlocks = append(eccBlocks, rsRemainder(blk, spec.eccPerBlock))
		if spec.g2Data > maxDataLen {
			maxDataLen = spec.g2Data
		}
	}

	out := make([]byte, 0, spec.totalData+totalBlocks*spec.eccPerBlock)
	for i := 0; i < maxDataLen; i++ {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				out = append(out, blk[i])
			}
		}
	}
	for i := 0; i < spec.eccPerBlock; i++ {
		for _, ecc := range eccBlocks {
			out = append(out, ecc[i])
		}
	}
	return out
}

func (m *matrix) placeFunctionPatterns(spec versionSpec) {
	// 1. Finder patterns + 1-module white separators
	m.placeFinder(0, 0)
	m.placeFinder(0, m.size-7)
	m.placeFinder(m.size-7, 0)

	// 2. Timing patterns (row 6 and col 6)
	for i := 8; i < m.size-8; i++ {
		dark := i%2 == 0
		m.setFunc(6, i, dark)
		m.setFunc(i, 6, dark)
	}

	// 3. Alignment patterns (Version >= 2)
	for _, r := range spec.alignCenters {
		for _, c := range spec.alignCenters {
			if (r <= 8 && c <= 8) || (r <= 8 && c >= m.size-9) || (r >= m.size-9 && c <= 8) {
				continue
			}
			m.placeAlignment(r, c)
		}
	}

	// 4. Reserve format information modules + set fixed dark module
	for i := 0; i <= 8; i++ {
		if i != 6 {
			m.setFunc(8, i, false)
			m.setFunc(i, 8, false)
		}
	}
	for i := 0; i < 8; i++ {
		m.setFunc(8, m.size-1-i, false)
	}
	for i := 0; i < 7; i++ {
		m.setFunc(m.size-1-i, 8, false)
	}
	m.setFunc(m.size-8, 8, true)

	// 5. Reserve version information modules (Version >= 7)
	if spec.version >= 7 {
		for r := 0; r < 6; r++ {
			for c := m.size - 11; c < m.size-8; c++ {
				m.setFunc(r, c, false)
				m.setFunc(c, r, false)
			}
		}
	}
}

func (m *matrix) placeFinder(top, left int) {
	for dr := -1; dr <= 7; dr++ {
		r := top + dr
		if r < 0 || r >= m.size {
			continue
		}
		for dc := -1; dc <= 7; dc++ {
			c := left + dc
			if c < 0 || c >= m.size {
				continue
			}
			inOuter := dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
			onBorder := dr == 0 || dr == 6 || dc == 0 || dc == 6
			inCenter := dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
			m.setFunc(r, c, inOuter && (onBorder || inCenter))
		}
	}
}

func (m *matrix) placeAlignment(centerR, centerC int) {
	for dr := -2; dr <= 2; dr++ {
		for dc := -2; dc <= 2; dc++ {
			dist := max(absInt(dr), absInt(dc))
			m.setFunc(centerR+dr, centerC+dc, dist == 0 || dist == 2)
		}
	}
}

func (m *matrix) placeDataBits(codewords []byte) {
	bitIdx := 0
	totalBits := len(codewords) * 8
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
				dark := false
				if bitIdx < totalBits {
					dark = (codewords[bitIdx>>3]>>uint(7-(bitIdx&7)))&1 != 0
					bitIdx++
				}
				m.modules[idx] = dark
			}
		}
		upward = !upward
	}
}

func (m *matrix) applyMask(mask int) *matrix {
	cp := &matrix{
		size:     m.size,
		version:  m.version,
		modules:  append([]bool(nil), m.modules...),
		function: m.function,
	}
	for r := 0; r < m.size; r++ {
		for c := 0; c < m.size; c++ {
			idx := r*m.size + c
			if cp.function[idx] {
				continue
			}
			var invert bool
			switch mask {
			case 0:
				invert = (r+c)%2 == 0
			case 1:
				invert = r%2 == 0
			case 2:
				invert = c%3 == 0
			case 3:
				invert = (r+c)%3 == 0
			case 4:
				invert = (r/2+c/3)%2 == 0
			case 5:
				invert = (r*c)%2+(r*c)%3 == 0
			case 6:
				invert = ((r*c)%2+(r*c)%3)%2 == 0
			case 7:
				invert = ((r+c)%2+(r*c)%3)%2 == 0
			}
			if invert {
				cp.modules[idx] = !cp.modules[idx]
			}
		}
	}
	return cp
}

// placeFormatInfo writes the 15-bit BCH-encoded format string for ECC Level M (00) + mask.
func (m *matrix) placeFormatInfo(mask int) {
	// ECC Level M format indicator bits = 00
	data := mask & 0x7
	rem := data << 10
	for i := 4; i >= 0; i-- {
		if (rem>>(uint(i)+10))&1 != 0 {
			rem ^= 0x537 << uint(i)
		}
	}
	bits := ((data << 10) | rem) ^ 0x5412

	bitAt := func(pos uint) bool {
		return (bits>>pos)&1 != 0
	}

	// Copy 1 (around top-left finder, MSB bit 14 at (8,0) to LSB bit 0 at (0,8))
	for i := 0; i <= 5; i++ {
		m.modules[8*m.size+i] = bitAt(uint(14 - i))
	}
	m.modules[8*m.size+7] = bitAt(8)
	m.modules[8*m.size+8] = bitAt(7)
	m.modules[7*m.size+8] = bitAt(6)
	for i := 0; i <= 5; i++ {
		m.modules[(5-i)*m.size+8] = bitAt(uint(5 - i))
	}

	// Copy 2 (bottom-left vertical bits 14..8, top-right horizontal bits 7..0)
	for i := 0; i < 7; i++ {
		m.modules[(m.size-1-i)*m.size+8] = bitAt(uint(14 - i))
	}
	for i := 0; i < 8; i++ {
		m.modules[8*m.size+(m.size-8+i)] = bitAt(uint(7 - i))
	}
}

// placeVersionInfo writes the 18-bit BCH(18,6) version info for Version >= 7.
func (m *matrix) placeVersionInfo(version int) {
	rem := version << 12
	for i := 5; i >= 0; i-- {
		if (rem>>(uint(i)+12))&1 != 0 {
			rem ^= 0x1f25 << uint(i)
		}
	}
	bits := (version << 12) | rem

	for i := 0; i < 18; i++ {
		dark := (bits>>uint(i))&1 != 0
		a := i / 3
		b := m.size - 11 + (i % 3)
		m.modules[a*m.size+b] = dark // top-right
		m.modules[b*m.size+a] = dark // bottom-left
	}
}

func (m *matrix) penalty() int {
	score := 0
	const patA = 0b10111010000
	const patB = 0b00001011101

	// N1 (runs >= 5) and N3 (1:1:3:1:1 finder-like patterns) along rows and columns
	scoreLine := func(at func(i int) bool) {
		runColor := at(0)
		runLen := 1
		win := 0
		if runColor {
			win = 1
		}
		for i := 1; i < m.size; i++ {
			v := at(i)
			if v == runColor {
				runLen++
			} else {
				if runLen >= 5 {
					score += 3 + (runLen - 5)
				}
				runColor = v
				runLen = 1
			}
			win = (win << 1) & 0x7ff
			if v {
				win |= 1
			}
			if i >= 10 && (win == patA || win == patB) {
				score += 40
			}
		}
		if runLen >= 5 {
			score += 3 + (runLen - 5)
		}
	}
	for i := 0; i < m.size; i++ {
		scoreLine(func(j int) bool { return m.at(i, j) })
		scoreLine(func(j int) bool { return m.at(j, i) })
	}

	// N2: 2x2 same-color blocks
	for r := 0; r < m.size-1; r++ {
		for c := 0; c < m.size-1; c++ {
			v := m.at(r, c)
			if v == m.at(r, c+1) && v == m.at(r+1, c) && v == m.at(r+1, c+1) {
				score += 3
			}
		}
	}

	// N4: balance of dark vs light modules
	dark := 0
	for _, v := range m.modules {
		if v {
			dark++
		}
	}
	total := m.size * m.size
	k := absInt(dark*100/total-50) / 5
	score += k * 10
	return score
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
