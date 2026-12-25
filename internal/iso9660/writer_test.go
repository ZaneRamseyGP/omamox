package iso9660

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildAndWriteCIDATAISO(t *testing.T) {
	files := []File{
		{Name: "user-data", Data: []byte("#cloud-config\nhostname: demo\n")},
		{Name: "meta-data", Data: []byte("instance-id: omamox-demo\nlocal-hostname: demo\n")},
		{Name: "omamox-provision.sh", Data: []byte("#!/bin/bash\necho hello omamox\n")},
	}

	data, err := Build("CIDATA", files)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(data)%sectorSize != 0 {
		t.Fatalf("ISO length %d not aligned to %d bytes", len(data), sectorSize)
	}

	// Verify PVD at sector 16
	pvd := data[16*sectorSize : 17*sectorSize]
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" {
		t.Fatalf("invalid PVD header: type=%d id=%q", pvd[0], string(pvd[1:6]))
	}
	volID := strings.TrimSpace(string(pvd[40:72]))
	if volID != "CIDATA" {
		t.Fatalf("expected volume ID CIDATA, got %q", volID)
	}

	// Verify Terminator at sector 17
	term := data[17*sectorSize : 18*sectorSize]
	if term[0] != 255 || string(term[1:6]) != "CD001" {
		t.Fatalf("invalid terminator descriptor")
	}

	// Parse root directory at sector 20 and verify SUSP + RRIP 1.12 records and file extents
	rootDir := data[20*sectorSize : 21*sectorSize]
	found := make(map[string][]byte)
	sawDot, sawDotDot := false, false
	offset := 0
	for offset < len(rootDir) {
		recLen := int(rootDir[offset])
		if recLen == 0 {
			break
		}
		rec := rootDir[offset : offset+recLen]
		extent := binary.LittleEndian.Uint32(rec[2:6])
		size := binary.LittleEndian.Uint32(rec[10:14])
		flags := rec[25]
		nameLen := int(rec[32])
		rawName := rec[33 : 33+nameLen]

		sysUseOffset := 33 + nameLen
		if nameLen%2 == 0 {
			sysUseOffset++
		}
		entries := parseSUSPEntries(t, rec[sysUseOffset:])

		switch {
		case flags&0x02 != 0 && nameLen == 1 && rawName[0] == 0x00:
			sawDot = true
			if recLen > 255 {
				t.Fatalf("root '.' record length %d exceeds 255", recLen)
			}
			for _, sig := range []string{"SP", "RR", "PX", "ER"} {
				if _, ok := entries[sig]; !ok {
					t.Fatalf("root '.' directory record missing SUSP/RRIP %s entry", sig)
				}
			}
			if mode := binary.LittleEndian.Uint32(entries["PX"][4:8]); mode != 0o040555 {
				t.Fatalf("root '.' PX mode = %#o, want 040555", mode)
			}
			if !bytes.Contains(entries["ER"], []byte("RRIP_1991A")) {
				t.Fatalf("root '.' ER record missing RRIP_1991A identifier")
			}
		case flags&0x02 != 0 && nameLen == 1 && rawName[0] == 0x01:
			sawDotDot = true
			px, ok := entries["PX"]
			if !ok {
				t.Fatalf("root '..' directory record missing PX entry")
			}
			if mode := binary.LittleEndian.Uint32(px[4:8]); mode != 0o040555 {
				t.Fatalf("root '..' PX mode = %#o, want 040555", mode)
			}
		case flags&0x02 == 0:
			px, ok := entries["PX"]
			if !ok {
				t.Fatalf("file record at offset %d missing Rock Ridge PX entry", offset)
			}
			if mode := binary.LittleEndian.Uint32(px[4:8]); mode != 0o100444 {
				t.Fatalf("file PX mode = %#o, want 0100444", mode)
			}
			nm, ok := entries["NM"]
			if !ok || len(nm) < 5 {
				t.Fatalf("file record at offset %d missing Rock Ridge NM entry", offset)
			}
			rrName := string(nm[5:])
			start := int(extent) * sectorSize
			found[rrName] = data[start : start+int(size)]
		}
		offset += recLen
	}
	if !sawDot || !sawDotDot {
		t.Fatalf("expected both '.' and '..' entries in root directory (dot=%v dotdot=%v)", sawDot, sawDotDot)
	}

	for _, f := range files {
		got, ok := found[f.Name]
		if !ok {
			t.Fatalf("file %q not found in ISO root directory (found: %v)", f.Name, found)
		}
		if !bytes.Equal(got, f.Data) {
			t.Fatalf("file %q content mismatch:\ngot:  %q\nwant: %q", f.Name, got, f.Data)
		}
	}

	// Also verify WriteFile writes identical image to disk with 0600 permissions
	outPath := filepath.Join(t.TempDir(), "seed.iso")
	if err := WriteFile(outPath, "CIDATA", files); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	st, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected seed.iso mode 0600, got %o", st.Mode().Perm())
	}
	onDisk, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(onDisk) != len(data) {
		t.Fatalf("on-disk ISO size %d != built size %d", len(onDisk), len(data))
	}

	// Verify libarchive/bsdtar reads Rock Ridge filenames cleanly with zero warnings
	if bsdtarBin, err := exec.LookPath("bsdtar"); err == nil {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(bsdtarBin, "tf", outPath)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("bsdtar tf seed.iso failed: %v (stderr=%q)", err, stderr.String())
		}
		if strings.TrimSpace(stderr.String()) != "" {
			t.Fatalf("bsdtar tf seed.iso emitted warnings on stderr: %q", stderr.String())
		}
		lines := strings.Fields(stdout.String())
		gotNames := make(map[string]bool, len(lines))
		for _, line := range lines {
			gotNames[strings.TrimPrefix(line, "./")] = true
		}
		for _, f := range files {
			if !gotNames[f.Name] {
				t.Fatalf("bsdtar tf missing %q; got %v", f.Name, lines)
			}
		}
	}
}

func parseSUSPEntries(t *testing.T, sysUse []byte) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	for pos := 0; pos+4 <= len(sysUse); {
		if sysUse[pos] == 0 && sysUse[pos+1] == 0 {
			break // trailing even-alignment padding byte(s)
		}
		sig := string(sysUse[pos : pos+2])
		entryLen := int(sysUse[pos+2])
		if entryLen < 4 || pos+entryLen > len(sysUse) {
			t.Fatalf("invalid SUSP entry %q len=%d at offset %d (remaining=%d)", sig, entryLen, pos, len(sysUse)-pos)
		}
		out[sig] = sysUse[pos : pos+entryLen]
		pos += entryLen
	}
	return out
}

func TestBuildRejectsOversizedFilename(t *testing.T) {
	longName := strings.Repeat("a", 230)
	if _, err := Build("TEST", []File{{Name: longName, Data: []byte("x")}}); err == nil {
		t.Fatalf("expected error for filename exceeding ISO directory record limit")
	}
}

func TestBuildEmptyFile(t *testing.T) {
	data, err := Build("TEST", []File{{Name: "empty.txt", Data: nil}})
	if err != nil {
		t.Fatalf("Build empty file: %v", err)
	}
	if len(data) < 22*sectorSize {
		t.Fatalf("unexpected ISO size %d", len(data))
	}
}

func BenchmarkSeedISO(b *testing.B) {
	files := []File{
		{Name: "meta-data", Data: []byte("instance-id: omamox-bench\nlocal-hostname: bench\n")},
		{Name: "user-data", Data: []byte("#cloud-config\nhostname: \"bench\"\nusers:\n  - name: \"omarchy\"\n")},
		{Name: "omamox-provision.sh", Data: []byte(strings.Repeat("# provisioning line\n", 100))},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Build("CIDATA", files); err != nil {
			b.Fatal(err)
		}
	}
}
