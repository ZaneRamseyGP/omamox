//go:build linux

package pty

import (
	"bytes"
	"io"
	"os/exec"
	"strings"
	"testing"
)

func TestOpenAndSetSize(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	if err := SetSize(master, 132, 42); err != nil {
		t.Fatalf("SetSize: %v", err)
	}
	cols, rows, err := GetSize(slave.Fd())
	if err != nil {
		t.Fatalf("GetSize: %v", err)
	}
	if cols != 132 || rows != 42 {
		t.Fatalf("GetSize = %dx%d, want 132x42", cols, rows)
	}
}

func TestStartCommandInPTY(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "stty size; echo omamox-pty-ok")
	master, err := Start(cmd, 111, 33)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer master.Close()

	var out bytes.Buffer
	buf := make([]byte, 1024)
	for {
		n, rerr := master.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if rerr != nil {
			// On Linux, reading PTY master returns EIO once slave closes.
			if rerr == io.EOF || strings.Contains(rerr.Error(), "input/output error") {
				break
			}
			break
		}
	}
	_ = cmd.Wait()

	got := out.String()
	if !strings.Contains(got, "33 111") {
		t.Errorf("expected stty size '33 111' in PTY output, got %q", got)
	}
	if !strings.Contains(got, "omamox-pty-ok") {
		t.Errorf("expected 'omamox-pty-ok' in PTY output, got %q", got)
	}
}
