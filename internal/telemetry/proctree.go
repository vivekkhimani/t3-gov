// Package telemetry implements read-only host process scanning, harness/worktree
// attribution, and RAM waste auditing for Release 1 (gov doctor and gov top).
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// Process represents a point-in-time snapshot of a single OS process.
type Process struct {
	PID        int     `json:"pid"`
	PPID       int     `json:"ppid"`
	PGID       int     `json:"pgid"`
	RSSBytes   uint64  `json:"rss_bytes"`
	CPUPercent float64 `json:"cpu_percent"`
	Command    string  `json:"command"`
	CWD        string  `json:"cwd,omitempty"`
}

// Scanner collects live OS process snapshots without mutating host state.
type Scanner struct {
	// RunCmd overrides subprocess execution in tests.
	RunCmd func(ctx context.Context, name string, args ...string) (string, error)
	// Readlink overrides /proc/<pid>/cwd reads on Linux in tests.
	Readlink func(path string) (string, error)
	// GOOS overrides runtime.GOOS in tests.
	GOOS string
}

// DefaultScanner returns a read-only Scanner configured for the current OS.
func DefaultScanner() *Scanner {
	return &Scanner{
		RunCmd:   defaultRunCmd,
		Readlink: os.Readlink,
		GOOS:     runtime.GOOS,
	}
}

func defaultRunCmd(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return string(out), fmt.Errorf("running %s: %w", name, err)
	}
	return string(out), nil
}

// Scan reads the host process table and enriches candidate coding-harness
// processes with their current working directory.
func (s *Scanner) Scan(ctx context.Context) ([]Process, error) {
	run := s.RunCmd
	if run == nil {
		run = defaultRunCmd
	}

	psOut, err := run(ctx, "ps", "-axo", "pid=,ppid=,pgid=,rss=,%cpu=,args=")
	if err != nil {
		return nil, fmt.Errorf("scanning process table: %w", err)
	}

	procs, err := ParsePSOutput(psOut)
	if err != nil {
		return nil, err
	}

	s.enrichCWDs(ctx, procs, run)
	return procs, nil
}

// ParsePSOutput parses output from `ps -axo pid=,ppid=,pgid=,rss=,%cpu=,args=`.
// RSS from ps is in KiB and converted to bytes.
func ParsePSOutput(out string) ([]Process, error) {
	var procs []Process

	for raw := range strings.SplitSeq(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		p, ok := parsePSLine(line)
		if !ok {
			continue
		}
		procs = append(procs, p)
	}

	if len(procs) == 0 {
		return nil, errors.New("parsing ps output: no processes found")
	}
	return procs, nil
}

func parsePSLine(line string) (Process, bool) {
	// Parse the 5 leading numeric columns while preserving the full command string intact.
	var cols [5]string
	rest := line
	for i := range cols {
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			return Process{}, false
		}
		idx := strings.IndexAny(rest, " \t")
		if idx < 0 {
			return Process{}, false
		}
		cols[i] = rest[:idx]
		rest = rest[idx:]
	}
	cmd := strings.TrimSpace(rest)
	if cmd == "" {
		return Process{}, false
	}

	pid, err := strconv.Atoi(cols[0])
	if err != nil || pid <= 0 {
		return Process{}, false
	}
	ppid, err := strconv.Atoi(cols[1])
	if err != nil || ppid < 0 {
		return Process{}, false
	}
	pgid, err := strconv.Atoi(cols[2])
	if err != nil || pgid < 0 {
		return Process{}, false
	}
	rssKiB, err := strconv.ParseUint(cols[3], 10, 64)
	if err != nil {
		return Process{}, false
	}
	cpuPct, err := strconv.ParseFloat(cols[4], 64)
	if err != nil {
		return Process{}, false
	}

	return Process{
		PID:        pid,
		PPID:       ppid,
		PGID:       pgid,
		RSSBytes:   rssKiB * 1024,
		CPUPercent: cpuPct,
		Command:    cmd,
	}, true
}

func (s *Scanner) enrichCWDs(
	ctx context.Context,
	procs []Process,
	run func(ctx context.Context, name string, args ...string) (string, error),
) {
	goos := s.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}

	// Only resolve CWD for processes that belong to a coding harness tree or
	// match a tracked development role, keeping lsof well under 50ms on macOS.
	byPID := make(map[int]int, len(procs))
	for i := range procs {
		byPID[procs[i].PID] = i
	}

	var candidateIndices []int
	for i := range procs {
		if isCWDCandidate(procs, byPID, i) {
			candidateIndices = append(candidateIndices, i)
		}
	}
	if len(candidateIndices) == 0 {
		return
	}

	switch goos {
	case "linux":
		readlink := s.Readlink
		if readlink == nil {
			readlink = os.Readlink
		}
		for _, idx := range candidateIndices {
			target, err := readlink(fmt.Sprintf("/proc/%d/cwd", procs[idx].PID))
			if err == nil && target != "" {
				procs[idx].CWD = target
			}
		}
	case "darwin":
		const batchSize = 80
		for start := 0; start < len(candidateIndices); start += batchSize {
			end := min(start+batchSize, len(candidateIndices))
			var pidStrs []string
			for _, idx := range candidateIndices[start:end] {
				pidStrs = append(pidStrs, strconv.Itoa(procs[idx].PID))
			}
			// lsof may return exit code 1 if one PID exited mid-scan while still emitting valid lines.
			out, _ := run(ctx, "lsof", "-n", "-P", "-a", "-d", "cwd", "-Fn", "-p", strings.Join(pidStrs, ","))
			cwds := ParseLSOFCWD(out)
			for _, idx := range candidateIndices[start:end] {
				if cwd, ok := cwds[procs[idx].PID]; ok {
					procs[idx].CWD = cwd
				}
			}
		}
	}
}

// ParseLSOFCWD parses `lsof -n -P -a -d cwd -Fn` output into a pid -> path map.
func ParseLSOFCWD(out string) map[int]string {
	cwds := make(map[int]string)
	var currentPID int

	for raw := range strings.SplitSeq(out, "\n") {
		line := strings.TrimSpace(raw)
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			if pid, err := strconv.Atoi(line[1:]); err == nil && pid > 0 {
				currentPID = pid
			} else {
				currentPID = 0
			}
		case 'n':
			if currentPID > 0 {
				path := line[1:]
				if strings.HasPrefix(path, "/") {
					cwds[currentPID] = path
				}
			}
		}
	}
	return cwds
}

func isCWDCandidate(procs []Process, byPID map[int]int, idx int) bool {
	if classifyRole(procs[idx].Command) != RoleOther {
		return true
	}
	if detectDirectHarness(procs[idx].Command) != HarnessStandalone {
		return true
	}
	// Walk up ancestors to catch shells/tools spawned by a coding harness.
	curr := procs[idx].PPID
	for range 12 {
		pIdx, ok := byPID[curr]
		if !ok || curr <= 1 {
			return false
		}
		if detectDirectHarness(procs[pIdx].Command) != HarnessStandalone {
			return true
		}
		curr = procs[pIdx].PPID
	}
	return false
}
