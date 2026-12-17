package osadapter

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type darwinVMStat struct {
	pageSize             uint64
	free                 uint64
	active               uint64
	inactive             uint64
	speculative          uint64
	wired                uint64
	purgeable            uint64
	anonymous            uint64
	hasAnonymous         bool
	occupiedByCompressor uint64
}

func parseDarwinVMStat(out string) (darwinVMStat, error) {
	var st darwinVMStat
	st.pageSize = 4096

	lines := strings.Split(out, "\n")
	parsedAny := false

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}

		// Header: "Mach Virtual Memory Statistics: (page size of 16384 bytes)"
		if strings.Contains(line, "page size of ") {
			if ps, ok := extractPageSize(line); ok {
				st.pageSize = ps
			}
			continue
		}

		key, valStr, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(strings.Trim(key, `"`))
		valStr = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(valStr), "."))
		val, err := strconv.ParseUint(valStr, 10, 64)
		if err != nil {
			continue
		}
		parsedAny = true

		switch key {
		case "Pages free":
			st.free = val
		case "Pages active":
			st.active = val
		case "Pages inactive":
			st.inactive = val
		case "Pages speculative":
			st.speculative = val
		case "Pages wired down":
			st.wired = val
		case "Pages purgeable":
			st.purgeable = val
		case "Anonymous pages":
			st.anonymous = val
			st.hasAnonymous = true
		case "Pages occupied by compressor":
			st.occupiedByCompressor = val
		}
	}

	if !parsedAny {
		return darwinVMStat{}, errors.New("parsing vm_stat: no page counters found")
	}
	return st, nil
}

func extractPageSize(header string) (uint64, bool) {
	const marker = "page size of "
	_, rest, ok := strings.Cut(header, marker)
	if !ok {
		return 0, false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}

// parseDarwinSwapUsage parses `sysctl -n vm.swapusage` output such as:
// "total = 16384.00M  used = 15731.88M  free = 652.12M  (encrypted)"
func parseDarwinSwapUsage(out string) (totalBytes, usedBytes uint64, err error) {
	fields := strings.Fields(out)
	var gotTotal, gotUsed bool

	for i := 0; i+2 < len(fields); i++ {
		if fields[i+1] != "=" {
			continue
		}
		switch fields[i] {
		case "total":
			totalBytes, err = parseSizeWithUnit(fields[i+2])
			if err != nil {
				return 0, 0, fmt.Errorf("parsing swap total %q: %w", fields[i+2], err)
			}
			gotTotal = true
		case "used":
			usedBytes, err = parseSizeWithUnit(fields[i+2])
			if err != nil {
				return 0, 0, fmt.Errorf("parsing swap used %q: %w", fields[i+2], err)
			}
			gotUsed = true
		}
	}

	if !gotTotal || !gotUsed {
		return 0, 0, fmt.Errorf("parsing vm.swapusage: missing total or used in %q", strings.TrimSpace(out))
	}
	return totalBytes, usedBytes, nil
}

func parseSizeWithUnit(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty size")
	}

	mult := float64(1)
	last := s[len(s)-1]
	numPart := s
	switch last {
	case 'K', 'k':
		mult = 1024
		numPart = s[:len(s)-1]
	case 'M', 'm':
		mult = 1024 * 1024
		numPart = s[:len(s)-1]
	case 'G', 'g':
		mult = 1024 * 1024 * 1024
		numPart = s[:len(s)-1]
	case 'T', 't':
		mult = 1024 * 1024 * 1024 * 1024
		numPart = s[:len(s)-1]
	case 'B', 'b':
		numPart = s[:len(s)-1]
	}

	v, err := strconv.ParseFloat(numPart, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return uint64(v * mult), nil
}

// parseDarwinPressureLevel maps XNU kern.memorystatus_vm_pressure_level values:
// 1 = NORMAL, 2 = WARN, 4 = CRITICAL.
func parseDarwinPressureLevel(out string) (MemoryPressure, error) {
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return "", fmt.Errorf("parsing kern.memorystatus_vm_pressure_level: %w", err)
	}
	switch {
	case n >= 4:
		return PressureCritical, nil
	case n >= 2:
		return PressureWarn, nil
	case n == 1:
		return PressureNormal, nil
	default:
		return "", fmt.Errorf("unexpected macOS memory pressure level: %d", n)
	}
}

// parseDarwinMemoryPressureOutput parses `memory_pressure -Q` output as a fallback.
func parseDarwinMemoryPressureOutput(out string) (MemoryPressure, error) {
	const prefix = "System-wide memory free percentage:"
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		after, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		pctStr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(after), "%"))
		pct, err := strconv.Atoi(pctStr)
		if err != nil {
			return "", fmt.Errorf("parsing memory_pressure percentage %q: %w", pctStr, err)
		}
		switch {
		case pct < 10:
			return PressureCritical, nil
		case pct < 25:
			return PressureWarn, nil
		default:
			return PressureNormal, nil
		}
	}
	return "", errors.New("parsing memory_pressure: free percentage line not found")
}

func buildDarwinSnapshot(
	totalBytes uint64,
	vm darwinVMStat,
	swapTotal, swapUsed uint64,
	pressure MemoryPressure,
	now time.Time,
) MemorySnapshot {
	compressedBytes := vm.occupiedByCompressor * vm.pageSize

	var usedBytes, availBytes uint64
	if vm.hasAnonymous {
		// Matches macOS Activity Monitor "Memory Used" = App (Anonymous) + Wired + Compressed.
		usedBytes = min((vm.anonymous+vm.wired+vm.occupiedByCompressor)*vm.pageSize, totalBytes)
		availBytes = totalBytes - usedBytes
	} else {
		availBytes = min((vm.free+vm.inactive+vm.speculative+vm.purgeable)*vm.pageSize, totalBytes)
		usedBytes = totalBytes - availBytes
	}

	if pressure == "" {
		pressure = pressureFromAvailRatio(totalBytes, availBytes)
	}

	return MemorySnapshot{
		TotalBytes:      totalBytes,
		AvailableBytes:  availBytes,
		UsedBytes:       usedBytes,
		SwapTotalBytes:  swapTotal,
		SwapUsedBytes:   swapUsed,
		CompressedBytes: compressedBytes,
		Pressure:        pressure,
		CapturedAt:      now,
	}
}
