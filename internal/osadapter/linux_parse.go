package osadapter

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type linuxMeminfo struct {
	totalBytes     uint64
	availableBytes uint64
	hasAvailable   bool
	freeBytes      uint64
	buffersBytes   uint64
	cachedBytes    uint64
	swapTotalBytes uint64
	swapFreeBytes  uint64
}

func parseLinuxMeminfo(content string) (linuxMeminfo, error) {
	var info linuxMeminfo
	var hasTotal bool

	for raw := range strings.SplitSeq(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}

		// /proc/meminfo reports values in kB (KiB = 1024 bytes).
		bytesVal := val
		if len(fields) >= 2 && strings.EqualFold(fields[1], "kB") {
			bytesVal = val * 1024
		}

		switch strings.TrimSpace(key) {
		case "MemTotal":
			info.totalBytes = bytesVal
			hasTotal = true
		case "MemAvailable":
			info.availableBytes = bytesVal
			info.hasAvailable = true
		case "MemFree":
			info.freeBytes = bytesVal
		case "Buffers":
			info.buffersBytes = bytesVal
		case "Cached":
			info.cachedBytes = bytesVal
		case "SwapTotal":
			info.swapTotalBytes = bytesVal
		case "SwapFree":
			info.swapFreeBytes = bytesVal
		}
	}

	if !hasTotal || info.totalBytes == 0 {
		return linuxMeminfo{}, errors.New("parsing /proc/meminfo: MemTotal not found")
	}
	if !info.hasAvailable {
		info.availableBytes = info.freeBytes + info.buffersBytes + info.cachedBytes
	}
	if info.availableBytes > info.totalBytes {
		info.availableBytes = info.totalBytes
	}
	return info, nil
}

type linuxPSI struct {
	someAvg10 float64
	fullAvg10 float64
	valid     bool
}

// parseLinuxPSI parses /proc/pressure/memory, e.g.:
//
//	some avg10=1.25 avg60=0.50 avg300=0.10 total=12345
//	full avg10=0.20 avg60=0.10 avg300=0.05 total=6789
func parseLinuxPSI(content string) (linuxPSI, error) {
	var psi linuxPSI
	for raw := range strings.SplitSeq(content, "\n") {
		fields := strings.Fields(raw)
		if len(fields) < 2 {
			continue
		}
		kind := fields[0]
		if kind != "some" && kind != "full" {
			continue
		}
		for _, tok := range fields[1:] {
			vStr, ok := strings.CutPrefix(tok, "avg10=")
			if !ok {
				continue
			}
			v, err := strconv.ParseFloat(vStr, 64)
			if err != nil {
				return linuxPSI{}, fmt.Errorf("parsing PSI %s avg10=%q: %w", kind, vStr, err)
			}
			if kind == "some" {
				psi.someAvg10 = v
			} else {
				psi.fullAvg10 = v
			}
			psi.valid = true
		}
	}

	if !psi.valid {
		return linuxPSI{}, errors.New("parsing /proc/pressure/memory: no some/full avg10 fields found")
	}
	return psi, nil
}

func buildLinuxSnapshot(info linuxMeminfo, psi linuxPSI, now time.Time) MemorySnapshot {
	usedBytes := info.totalBytes - info.availableBytes
	var swapUsed uint64
	if info.swapTotalBytes >= info.swapFreeBytes {
		swapUsed = info.swapTotalBytes - info.swapFreeBytes
	}

	pressure := pressureFromAvailRatio(info.totalBytes, info.availableBytes)
	if psi.valid {
		switch {
		case psi.fullAvg10 >= 10.0 || psi.someAvg10 >= 40.0:
			pressure = PressureCritical
		case (psi.fullAvg10 >= 2.0 || psi.someAvg10 >= 15.0) && pressure == PressureNormal:
			pressure = PressureWarn
		}
	}

	return MemorySnapshot{
		TotalBytes:     info.totalBytes,
		AvailableBytes: info.availableBytes,
		UsedBytes:      usedBytes,
		SwapTotalBytes: info.swapTotalBytes,
		SwapUsedBytes:  swapUsed,
		Pressure:       pressure,
		CapturedAt:     now,
	}
}
