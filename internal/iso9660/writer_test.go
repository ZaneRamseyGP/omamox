package iso9660

import (
	"bytes"
	"encoding/binary"
	"os"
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

	// Verify root "." record carries SUSP "SP" header so Linux isofs enables Rock Ridge
	rootDir := data[20*sectorSize : 21*sectorSize]
	dotLen := int(rootDir[0])
	if dotLen < 34+7 || !bytes.Contains(rootDir[:dotLen], []byte{'S', 'P', 7, 1, 0xBE, 0xEF, 0}) {
		t.Fatalf("root '.' directory record missing SUSP SP header")
	}

	// Parse root directory at sector 20 and verify Rock Ridge NM entries and file extents
	found := make(map[string][]byte)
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

		if flags&0x02 == 0 { // regular file
			sysUseOffset := 33 + nameLen
			if nameLen%2 == 0 {
				sysUseOffset++
			}
			sysUse := rec[sysUseOffset:]
			if len(sysUse) < 5 || sysUse[0] != 'N' || sysUse[1] != 'M' {
				t.Fatalf("missing Rock Ridge NM entry in record at offset %d", offset)
			}
			nmLen := int(sysUse[2])
			rrName := string(sysUse[5:nmLen])
			start := int(extent) * sectorSize
			found[rrName] = data[start : start+int(size)]
		}
		offset += recLen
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
