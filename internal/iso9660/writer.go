// Package iso9660 writes minimal ISO 9660 images with Rock Ridge filenames
// for cloud-init NoCloud (CIDATA) seed disks without external tools.
package iso9660

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"time"

	"omamox/internal/config"
)

const sectorSize = 2048

// File represents a file to place in the ISO root directory.
type File struct {
	Name string
	Data []byte
}

// WriteFile atomically writes a minimal ISO 9660 + Rock Ridge image with 0600 permissions
// so initial cloud-init/provisioning credentials are not world-readable.
func WriteFile(path, volumeID string, files []File) error {
	data, err := Build(volumeID, files)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data, 0o600)
}

// Build constructs an ISO 9660 image with volumeID and flat root directory files.
func Build(volumeID string, files []File) ([]byte, error) {
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool {
		return strings.ToUpper(sorted[i].Name) < strings.ToUpper(sorted[j].Name)
	})

	// Layout:
	// Sectors 0..15: System area (zeros)
	// Sector 16:     Primary Volume Descriptor (PVD)
	// Sector 17:     Volume Descriptor Set Terminator
	// Sector 18:     Type-L Path Table
	// Sector 19:     Type-M Path Table
	// Sector 20:     Root Directory (single sector, fits dozens of seed files)
	// Sector 21+:    File extents
	const (
		pvdSector      = 16
		termSector     = 17
		lPathSector    = 18
		mPathSector    = 19
		rootDirSector  = 20
		firstDataSect  = 21
	)

	now := time.Now().UTC()

	// Assign file extents
	type placedFile struct {
		file   File
		sector uint32
	}
	placed := make([]placedFile, len(sorted))
	nextSector := uint32(firstDataSect)
	for i, f := range sorted {
		placed[i] = placedFile{file: f, sector: nextSector}
		sectors := uint32((len(f.Data) + sectorSize - 1) / sectorSize)
		if sectors == 0 {
			sectors = 1
		}
		nextSector += sectors
	}
	totalSectors := nextSector

	// Build root directory entries with full SUSP + RRIP 1.12 records.
	var rootBuf bytes.Buffer
	var dotSysUse bytes.Buffer
	dotSysUse.Write(makeSUSPSP())
	dotSysUse.Write(makeRockRidgeRR(rrFlagPX))
	dotSysUse.Write(makeRockRidgePX(0o040555, 2, 0, 0, 1))
	dotSysUse.Write(makeRockRidgeER())
	dotRec, err := makeDirRecord([]byte{0x00}, rootDirSector, sectorSize, true, now, dotSysUse.Bytes())
	if err != nil {
		return nil, err
	}
	rootBuf.Write(dotRec)

	// ".." entry with POSIX directory attributes
	var dotDotSysUse bytes.Buffer
	dotDotSysUse.Write(makeRockRidgeRR(rrFlagPX))
	dotDotSysUse.Write(makeRockRidgePX(0o040555, 2, 0, 0, 1))
	dotDotRec, err := makeDirRecord([]byte{0x01}, rootDirSector, sectorSize, true, now, dotDotSysUse.Bytes())
	if err != nil {
		return nil, err
	}
	rootBuf.Write(dotDotRec)

	for i, pf := range placed {
		isoName := toISOName(pf.file.Name)
		// Rock Ridge RR + PX + NM preserves POSIX file mode and exact lowercase/hyphen names like "user-data"
		nm, err := makeRockRidgeNM(pf.file.Name)
		if err != nil {
			return nil, err
		}
		var fileSysUse bytes.Buffer
		fileSysUse.Write(makeRockRidgeRR(rrFlagPX | rrFlagNM))
		fileSysUse.Write(makeRockRidgePX(0o100444, 1, 0, 0, uint32(i+2)))
		fileSysUse.Write(nm)
		rec, err := makeDirRecord([]byte(isoName), pf.sector, uint32(len(pf.file.Data)), false, now, fileSysUse.Bytes())
		if err != nil {
			return nil, err
		}
		if rootBuf.Len()+len(rec) > sectorSize {
			return nil, fmt.Errorf("root directory exceeds single ISO sector")
		}
		rootBuf.Write(rec)
	}
	rootDirData := make([]byte, sectorSize)
	copy(rootDirData, rootBuf.Bytes())

	// Build Path Tables (just root entry)
	lPath := make([]byte, sectorSize)
	lPath[0] = 1 // len of dir id
	lPath[1] = 0 // ext attr
	binary.LittleEndian.PutUint32(lPath[2:6], rootDirSector)
	binary.LittleEndian.PutUint16(lPath[6:8], 1) // parent
	lPath[8] = 0x00

	mPath := make([]byte, sectorSize)
	mPath[0] = 1
	mPath[1] = 0
	binary.BigEndian.PutUint32(mPath[2:6], rootDirSector)
	binary.BigEndian.PutUint16(mPath[6:8], 1)
	mPath[8] = 0x00

	// Build PVD
	pvd := make([]byte, sectorSize)
	pvd[0] = 1 // Primary Volume Descriptor
	copy(pvd[1:6], "CD001")
	pvd[6] = 1 // Version
	copyPadded(pvd[8:40], "LINUX", 32)
	copyPadded(pvd[40:72], strings.ToUpper(volumeID), 32)
	putBoth32(pvd[80:88], totalSectors)
	putBoth16(pvd[120:124], 1) // volume set size
	putBoth16(pvd[124:128], 1) // volume seq num
	putBoth16(pvd[128:132], sectorSize)
	putBoth32(pvd[132:140], 10) // path table size
	binary.LittleEndian.PutUint32(pvd[140:144], lPathSector)
	binary.BigEndian.PutUint32(pvd[148:152], mPathSector)

	// Root directory record inside PVD (34 bytes at offset 156)
	rootRec, err := makeDirRecord([]byte{0x00}, rootDirSector, sectorSize, true, now, nil)
	if err != nil {
		return nil, err
	}
	copy(pvd[156:190], rootRec[:34])

	copyPadded(pvd[190:318], "OMAMOX", 128)
	copyPadded(pvd[318:446], "OMAMOX", 128)
	copyPadded(pvd[446:574], "OMAMOX", 128)
	copyPadded(pvd[574:702], "OMAMOX NOCLOUD SEED", 128)
	copy(pvd[813:830], formatPVDDate(now))
	copy(pvd[830:847], formatPVDDate(now))
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1 // File structure version

	// Build Terminator
	term := make([]byte, sectorSize)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	// Assemble full ISO image
	out := make([]byte, int(totalSectors)*sectorSize)
	copy(out[pvdSector*sectorSize:], pvd)
	copy(out[termSector*sectorSize:], term)
	copy(out[lPathSector*sectorSize:], lPath)
	copy(out[mPathSector*sectorSize:], mPath)
	copy(out[rootDirSector*sectorSize:], rootDirData)
	for _, pf := range placed {
		copy(out[int(pf.sector)*sectorSize:], pf.file.Data)
	}
	return out, nil
}

func makeDirRecord(name []byte, extent, size uint32, isDir bool, ts time.Time, sysUse []byte) ([]byte, error) {
	if len(name) > 220 {
		return nil, fmt.Errorf("iso9660 filename too long (%d bytes)", len(name))
	}
	baseLen := 33 + len(name)
	if len(name)%2 == 0 {
		baseLen++ // padding byte so System Use starts on even offset
	}
	totalLen := baseLen + len(sysUse)
	if totalLen%2 != 0 {
		totalLen++
	}
	if totalLen > 255 {
		return nil, fmt.Errorf("iso9660 directory record length %d exceeds 255 bytes", totalLen)
	}
	rec := make([]byte, totalLen)
	rec[0] = byte(totalLen)
	rec[1] = 0 // extended attribute record length
	putBoth32(rec[2:10], extent)
	putBoth32(rec[10:18], size)
	rec[18] = byte(ts.Year() - 1900)
	rec[19] = byte(ts.Month())
	rec[20] = byte(ts.Day())
	rec[21] = byte(ts.Hour())
	rec[22] = byte(ts.Minute())
	rec[23] = byte(ts.Second())
	rec[24] = 0 // UTC offset
	if isDir {
		rec[25] = 0x02
	}
	putBoth16(rec[28:32], 1) // volume sequence number
	rec[32] = byte(len(name))
	copy(rec[33:], name)
	copy(rec[baseLen:], sysUse)
	return rec, nil
}

const (
	rrFlagPX byte = 0x01
	rrFlagNM byte = 0x08
)

func makeSUSPSP() []byte {
	return []byte{'S', 'P', 7, 1, 0xBE, 0xEF, 0}
}

func makeRockRidgeRR(flags byte) []byte {
	return []byte{'R', 'R', 5, 1, flags}
}

func makeRockRidgePX(mode, nlink, uid, gid, ino uint32) []byte {
	b := make([]byte, 44)
	b[0] = 'P'
	b[1] = 'X'
	b[2] = 44
	b[3] = 1
	putBoth32(b[4:12], mode)
	putBoth32(b[12:20], nlink)
	putBoth32(b[20:28], uid)
	putBoth32(b[28:36], gid)
	putBoth32(b[36:44], ino)
	return b
}

func makeRockRidgeER() []byte {
	const (
		extID  = "RRIP_1991A"
		extDes = "THE ROCK RIDGE INTERCHANGE PROTOCOL PROVIDES SUPPORT FOR POSIX FILE SYSTEM SEMANTICS"
		extSrc = "IEEE P1282"
	)
	total := 8 + len(extID) + len(extDes) + len(extSrc)
	b := make([]byte, total)
	b[0] = 'E'
	b[1] = 'R'
	b[2] = byte(total)
	b[3] = 1
	b[4] = byte(len(extID))
	b[5] = byte(len(extDes))
	b[6] = byte(len(extSrc))
	b[7] = 1 // extension version
	off := 8
	off += copy(b[off:], extID)
	off += copy(b[off:], extDes)
	copy(b[off:], extSrc)
	return b
}

func makeRockRidgeNM(name string) ([]byte, error) {
	// SUSP "NM" entry: 'N', 'M', length, version(1), flags(0), name bytes...
	if 5+len(name) > 255 {
		return nil, fmt.Errorf("rock ridge NM name %q exceeds 250 bytes", name)
	}
	b := make([]byte, 5+len(name))
	b[0] = 'N'
	b[1] = 'M'
	b[2] = byte(len(b))
	b[3] = 1
	b[4] = 0
	copy(b[5:], name)
	return b, nil
}

func toISOName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String() + ";1"
}

func copyPadded(dst []byte, s string, width int) {
	for i := 0; i < width && i < len(dst); i++ {
		dst[i] = ' '
	}
	if len(s) > width {
		s = s[:width]
	}
	copy(dst, s)
}

func putBoth16(dst []byte, v uint16) {
	binary.LittleEndian.PutUint16(dst[0:2], v)
	binary.BigEndian.PutUint16(dst[2:4], v)
}

func putBoth32(dst []byte, v uint32) {
	binary.LittleEndian.PutUint32(dst[0:4], v)
	binary.BigEndian.PutUint32(dst[4:8], v)
}

func formatPVDDate(t time.Time) string {
	return fmt.Sprintf("%04d%02d%02d%02d%02d%02d00\x00",
		t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second())
}
