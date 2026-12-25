package qemu

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

const linuxClkTck = 100.0

// ProcSample captures a point-in-time CPU tick counter and resident set size (RSS)
// for a running QEMU process from Linux procfs.
type ProcSample struct {
	CPUTicks  uint64
	SampledAt time.Time
	RSSBytes  uint64
}

// ReadProcSample reads utime+stime CPU ticks from /proc/<pid>/stat and VmRSS from
// /proc/<pid>/status for pid.
func ReadProcSample(pid int) (ProcSample, error) {
	if pid <= 0 {
		return ProcSample{}, fmt.Errorf("invalid pid %d", pid)
	}
	statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ProcSample{}, err
	}
	ticks, err := parseProcStat(string(statRaw))
	if err != nil {
		return ProcSample{}, err
	}
	statusRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return ProcSample{}, err
	}
	return ProcSample{
		CPUTicks:  ticks,
		SampledAt: time.Now(),
		RSSBytes:  parseProcStatusRSS(string(statusRaw)),
	}, nil
}

// ComputeCPUPercent returns the percentage of one CPU core consumed between prev and cur,
// rounded to 1 decimal place (and >= 0). Multi-vCPU QEMU processes may exceed 100%.
func ComputeCPUPercent(prev, cur ProcSample) float64 {
	if prev.SampledAt.IsZero() || !cur.SampledAt.After(prev.SampledAt) {
		return 0
	}
	if cur.CPUTicks <= prev.CPUTicks {
		return 0
	}
	elapsed := cur.SampledAt.Sub(prev.SampledAt).Seconds()
	if elapsed <= 0 {
		return 0
	}
	deltaTicks := float64(cur.CPUTicks - prev.CPUTicks)
	pct := (deltaTicks / linuxClkTck) / elapsed * 100.0
	if pct <= 0 || math.IsNaN(pct) || math.IsInf(pct, 0) {
		return 0
	}
	return math.Round(pct*10) / 10
}

// parseProcStat extracts utime + stime (fields 14 and 15 in /proc/<pid>/stat),
// safely handling arbitrary process names (comm) containing spaces or parentheses.
func parseProcStat(data string) (uint64, error) {
	idx := strings.LastIndexByte(data, ')')
	if idx < 0 || idx+1 >= len(data) {
		return 0, fmt.Errorf("malformed /proc stat: missing closing comm paren")
	}
	fields := strings.Fields(data[idx+1:])
	// After ")": index 0 is state (field 3), so field 14 (utime) is index 11 and field 15 (stime) is index 12.
	if len(fields) < 13 {
		return 0, fmt.Errorf("malformed /proc stat: expected at least 13 fields after comm, got %d", len(fields))
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse utime: %w", err)
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse stime: %w", err)
	}
	return utime + stime, nil
}

// parseProcStatusRSS extracts VmRSS from /proc/<pid>/status (reported in kB/KiB) and converts to bytes.
func parseProcStatusRSS(data string) uint64 {
	for _, line := range strings.Split(data, "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kib * 1024
	}
	return 0
}
