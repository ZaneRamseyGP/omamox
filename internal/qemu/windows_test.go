package qemu

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"omamox/internal/model"
)

func TestDetectHostGPUsFromSysfs(t *testing.T) {
	root := t.TempDir()
	sysfs := filepath.Join(root, "devices")
	iommuRoot := filepath.Join(root, "iommu_groups")
	drvRoot := filepath.Join(root, "drivers")
	for _, d := range []string{
		sysfs,
		filepath.Join(iommuRoot, "12"),
		filepath.Join(iommuRoot, "15"),
		filepath.Join(iommuRoot, "20"),
		filepath.Join(drvRoot, "amdgpu"),
		filepath.Join(drvRoot, "vfio-pci"),
		filepath.Join(drvRoot, "snd_hda_intel"),
		filepath.Join(drvRoot, "nvme"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	makeDev := func(bdf, class, vendor, device, iommuGrp, driver string) {
		dir := filepath.Join(sysfs, bdf)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "class"), []byte(class+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "vendor"), []byte(vendor+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "device"), []byte(device+"\n"), 0o644)
		if iommuGrp != "" {
			if err := os.Symlink(filepath.Join(iommuRoot, iommuGrp), filepath.Join(dir, "iommu_group")); err != nil {
				t.Fatal(err)
			}
		}
		if driver != "" {
			if err := os.Symlink(filepath.Join(drvRoot, driver), filepath.Join(dir, "driver")); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Dual-GPU laptop (e.g. ROG Zephyrus G14): NVIDIA dGPU + HDMI audio in IOMMU group 15 bound to vfio-pci,
	// AMD iGPU in IOMMU group 12 bound to amdgpu, unrelated onboard audio in group 20, plus an NVMe controller.
	makeDev("0000:01:00.0", "0x030000", "0x10de", "0x28e0", "15", "vfio-pci")
	makeDev("0000:01:00.1", "0x040300", "0x10de", "0x22be", "15", "vfio-pci")
	makeDev("0000:65:00.0", "0x030200", "0x1002", "0x15bf", "12", "amdgpu")
	makeDev("0000:65:00.6", "0x040300", "0x1022", "0x15e3", "20", "snd_hda_intel")
	makeDev("0000:02:00.0", "0x010802", "0x144d", "0xa80a", "10", "nvme")

	gpus := DetectHostGPUsFromSysfs(sysfs)
	if len(gpus) != 2 {
		t.Fatalf("expected 2 GPUs, got %d: %+v", len(gpus), gpus)
	}

	nv := gpus[0]
	if nv.BDF != "0000:01:00.0" || nv.Vendor != "NVIDIA" || nv.VendorID != "0x10de" || nv.DeviceID != "0x28e0" {
		t.Fatalf("unexpected NVIDIA GPU: %+v", nv)
	}
	if nv.IOMMUGroup != "15" || nv.Driver != "vfio-pci" || !nv.VFIOReady {
		t.Fatalf("expected NVIDIA VFIO ready in group 15, got %+v", nv)
	}
	if !slices.Equal(nv.AudioBDFs, []string{"0000:01:00.1"}) {
		t.Fatalf("expected companion HDMI audio 0000:01:00.1, got %v", nv.AudioBDFs)
	}

	amd := gpus[1]
	if amd.BDF != "0000:65:00.0" || amd.Vendor != "AMD" || amd.Driver != "amdgpu" || amd.VFIOReady {
		t.Fatalf("unexpected AMD iGPU: %+v", amd)
	}
	if len(amd.AudioBDFs) != 0 {
		t.Fatalf("expected no audio in group 12, got %v", amd.AudioBDFs)
	}

	// CheckVFIOBoundInSysfs assertions: whole IOMMU group is verified (bridges allowed, non-bridge peers must be vfio-pci)
	if err := CheckVFIOBoundInSysfs(sysfs, "01:00.0"); err != nil {
		t.Fatalf("expected 01:00.0 bound to vfio-pci: %v", err)
	}
	if err := CheckVFIOBoundInSysfs(sysfs, "65:00.0"); err == nil || !strings.Contains(err.Error(), "amdgpu") || !strings.Contains(err.Error(), "1002:15bf") {
		t.Fatalf("expected actionable error for amdgpu device, got: %v", err)
	}

	// Add a PCI bridge (class 0x060400) in group 15 -> still passes
	if err := os.MkdirAll(filepath.Join(drvRoot, "pcieport"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeDev("0000:00:01.0", "0x060400", "0x1022", "0x14db", "15", "pcieport")
	if err := CheckVFIOBoundInSysfs(sysfs, "01:00.0"); err != nil {
		t.Fatalf("PCI bridge in same IOMMU group should be allowed: %v", err)
	}

	// Add a non-bridge companion device bound to host driver in group 15 -> must fail!
	makeDev("0000:01:00.2", "0x0c0330", "0x10de", "0x22bf", "15", "snd_hda_intel")
	if err := CheckVFIOBoundInSysfs(sysfs, "01:00.0"); err == nil || !strings.Contains(err.Error(), "0000:01:00.2") || !strings.Contains(err.Error(), "IOMMU group 15") {
		t.Fatalf("expected CheckVFIOBoundInSysfs to fail when IOMMU group companion is not bound to vfio-pci, got %v", err)
	}
}

func TestPrepareLookingGlassSHMSafety(t *testing.T) {
	dir := t.TempDir()
	shmFile := filepath.Join(dir, "lg-test")
	if err := prepareLookingGlassSHM(shmFile, 1); err != nil {
		t.Fatalf("prepareLookingGlassSHM: %v", err)
	}
	fi, err := os.Lstat(shmFile)
	if err != nil {
		t.Fatalf("lstat shm: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", fi.Mode().Perm())
	}
	if fi.Size() != 1024*1024 {
		t.Fatalf("expected 1 MiB size, got %d", fi.Size())
	}

	// Symlink target must be rejected via O_NOFOLLOW
	target := filepath.Join(dir, "precious")
	_ = os.WriteFile(target, []byte("keep"), 0o600)
	link := filepath.Join(dir, "lg-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := prepareLookingGlassSHM(link, 1); err == nil {
		t.Fatalf("expected prepareLookingGlassSHM to reject symlink")
	}
}

func TestValidatePCIDevices(t *testing.T) {
	got, err := ValidatePCIDevices([]string{"01:00.0", "0000:01:00.1", "0000:01:00.0", " 0A:00.2 "})
	if err != nil {
		t.Fatalf("ValidatePCIDevices: %v", err)
	}
	want := []string{"0000:01:00.0", "0000:01:00.1", "0000:0a:00.2"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	for _, bad := range []string{"", "01:00", "01:00.8", "gggg:01:00.0", "01:00.0,multifunction=on"} {
		if _, err := ValidatePCIDevices([]string{bad}); err == nil {
			t.Errorf("expected invalid BDF %q to fail", bad)
		}
	}
}

func TestBuildArgsWithBootWindowsAndVFIO(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(paths.OVMFVarsQCOW2, []byte("vars"), 0o600)
	_ = os.WriteFile(paths.SeedISO, []byte("seed"), 0o600)

	caps := Capabilities{
		Arch:                "amd64",
		QEMUBinary:          "/usr/bin/qemu-system-x86_64",
		OVMFCodePath:        "/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		OVMFVarsPath:        "/usr/share/edk2/x64/OVMF_VARS.4m.fd",
		OVMFSecbootCodePath: "/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd",
		OVMFSecbootVarsPath: "/usr/share/edk2/x64/OVMF_VARS.ms.4m.fd",
		KVM:                 true,
	}

	// 1. Verify plain Linux VM is 100% unaffected.
	linuxVM := &model.VM{
		Name:     "omarchy-1",
		VCPUs:    4,
		MemoryMB: 4096,
		UEFI:     true,
	}
	linuxArgs := BuildArgsWithBoot(linuxVM, paths, BootOptions{}, caps)
	linuxJoined := strings.Join(linuxArgs, " ")
	if !strings.Contains(linuxJoined, "-rtc base=utc,clock=host") {
		t.Fatalf("expected UTC RTC for Linux VM: %s", linuxJoined)
	}
	if !strings.Contains(linuxJoined, "-cpu host") || strings.Contains(linuxJoined, "hv_relaxed") {
		t.Fatalf("expected clean -cpu host for Linux VM: %s", linuxJoined)
	}
	if strings.Contains(linuxJoined, "smm=on") || strings.Contains(linuxJoined, "chrtpm") || strings.Contains(linuxJoined, "vfio-pci") || strings.Contains(linuxJoined, "ivshmem") {
		t.Fatalf("unexpected Windows/VFIO args in Linux VM: %s", linuxJoined)
	}
	if !strings.Contains(linuxJoined, "virtio-scsi-pci,id=omamox-seed-scsi") {
		t.Fatalf("expected Linux seed ISO on virtio-scsi-pci: %s", linuxJoined)
	}

	// 2. Verify Windows 11 + Secure Boot + TPM + multi-function VFIO + Looking Glass + VirtIO ISO.
	winVM := &model.VM{
		Name:           "win11-game",
		VCPUs:          8,
		MemoryMB:       16384,
		UEFI:           true,
		Windows:        true,
		TPM:            true,
		SecureBoot:     true,
		PCIDevices:     []string{"0000:01:00.0", "0000:01:00.1", "0000:04:00.0"},
		LookingGlassMB: 64,
	}
	winArgs := BuildArgsWithBoot(winVM, paths, BootOptions{
		ISOPath:          "/isos/win11.iso",
		VirtIOWinISOPath: "/isos/virtio-win.iso",
	}, caps)
	joined := strings.Join(winArgs, " ")

	for _, want := range []string{
		"-machine q35,smm=on",
		"-rtc base=localtime,clock=host",
		"host,hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_vpindex,hv_runtime,hv_synic,hv_stimer,hv_time,hv_vendor_id=omamox,kvm=off",
		"-global driver=cfi.pflash01,property=secure,value=on",
		"file=/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd",
		"-chardev socket,id=chrtpm,path=" + paths.TPMSock,
		"-tpmdev emulator,id=tpm0,chardev=chrtpm",
		"-device tpm-tis,tpmdev=tpm0",
		"-device vfio-pci,host=0000:01:00.0",
		"-device vfio-pci,host=0000:01:00.1",
		"-device vfio-pci,host=0000:04:00.0",
		"-object memory-backend-file,id=ivshmem,share=on,mem-path=/dev/shm/omamox-lg-win11-game,size=64M",
		"-device ivshmem-plain,memdev=ivshmem,bus=pcie.0",
		"id=virtio-win,media=cdrom,readonly=on,file=/isos/virtio-win.iso",
		"-device ide-cd,drive=virtio-win",
		"-device ide-cd,id=omamox-seed-dev,drive=omamox-seed",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected QEMU arg %q in:\n%s", want, joined)
		}
	}
	// Ensure ineffective multifunction=on without addr= is not emitted.
	if strings.Contains(joined, "multifunction=on") {
		t.Errorf("multifunction=on without addr= should not be emitted: %s", joined)
	}
}

func TestWindowsUnattendXMLAndISO(t *testing.T) {
	xmlStr := BuildWindowsUnattendXML(WindowsUnattendOptions{
		Hostname: "win11-gaming-rig-01",
		Username: "gamer",
		Password: "p@ss<&>\"'123",
	})

	// Must parse cleanly as valid XML
	var doc any
	if err := xml.Unmarshal([]byte(xmlStr), &doc); err != nil {
		t.Fatalf("Autounattend.xml is not valid XML: %v\n%s", err, xmlStr)
	}
	for _, want := range []string{
		"<DiskConfiguration>",
		"<WillWipeDisk>true</WillWipeDisk>",
		"<Type>EFI</Type>",
		"<Size>260</Size>",
		"<Type>MSR</Type>",
		"<Size>16</Size>",
		"<Format>FAT32</Format>",
		"<Format>NTFS</Format>",
		"<Extend>true</Extend>",
		"<ImageInstall>",
		"<Key>/IMAGE/INDEX</Key>",
		"<Value>1</Value>",
		"<InstallTo>",
		"<PartitionID>3</PartitionID>",
		"BypassNRO",
		"BypassTPMCheck",
		"BypassSecureBootCheck",
		"BypassRAMCheck",
		`viostor\w11\amd64`,
		`NetKVM\w11\amd64`,
		"<ComputerName>win11-gaming-ri</ComputerName>",
		"<Name>gamer</Name>",
		"<Value>p@ss&lt;&amp;&gt;&#34;&#39;123</Value>",
		"qemu-ga-x86_64.msi",
		"OpenSSH.Server~~~~0.0.1.0",
	} {
		if !strings.Contains(xmlStr, want) {
			t.Errorf("Autounattend.xml missing %q", want)
		}
	}

	isoPath := filepath.Join(t.TempDir(), "seed.iso")
	if err := WriteWindowsUnattendISO(isoPath, WindowsUnattendOptions{
		Hostname: "win11-test",
		Username: "omarchy",
		Password: "secret",
	}); err != nil {
		t.Fatalf("WriteWindowsUnattendISO: %v", err)
	}

	raw, err := os.ReadFile(isoPath)
	if err != nil {
		t.Fatalf("read ISO: %v", err)
	}
	if !bytes.Contains(raw, []byte("CD001")) {
		t.Fatalf("missing ISO 9660 CD001 signature")
	}
	if !bytes.Contains(raw, []byte("AUTOUNATTEND.XML;1")) {
		t.Fatalf("missing AUTOUNATTEND.XML;1 directory entry in ISO")
	}
	if !bytes.Contains(raw, []byte("BypassNRO")) || !bytes.Contains(raw, []byte("qemu-ga-x86_64.msi")) {
		t.Fatalf("missing Autounattend.xml payload inside ISO")
	}
}
