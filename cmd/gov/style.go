package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

type ansiStyle struct {
	enabled bool
}

func styleFor(w io.Writer) ansiStyle {
	if os.Getenv("NO_COLOR") != "" {
		return ansiStyle{enabled: false}
	}
	f, ok := w.(*os.File)
	if !ok {
		return ansiStyle{enabled: false}
	}
	fi, err := f.Stat()
	if err != nil {
		return ansiStyle{enabled: false}
	}
	return ansiStyle{enabled: fi.Mode()&os.ModeCharDevice != 0}
}

func (s ansiStyle) bold(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[1m" + v + "\x1b[0m"
}

func (s ansiStyle) dim(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[2m" + v + "\x1b[0m"
}

func (s ansiStyle) green(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[1;32m" + v + "\x1b[0m"
}

func (s ansiStyle) yellow(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[1;33m" + v + "\x1b[0m"
}

func (s ansiStyle) red(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[1;31m" + v + "\x1b[0m"
}

func (s ansiStyle) cyan(v string) string {
	if !s.enabled {
		return v
	}
	return "\x1b[1;36m" + v + "\x1b[0m"
}

func (s ansiStyle) pressure(p osadapter.MemoryPressure) string {
	switch p {
	case osadapter.PressureCritical:
		return s.red("critical")
	case osadapter.PressureWarn:
		return s.yellow("warn")
	case osadapter.PressureNormal:
		return s.green("normal")
	default:
		return string(p)
	}
}

func (s ansiStyle) ramBar(used, total uint64, width int) string {
	if total == 0 || width <= 0 {
		return ""
	}
	pct := min(float64(used)/float64(total), 1.0)
	filled := min(int(pct*float64(width)+0.5), width)
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	label := fmt.Sprintf("[%s] %.0f%%", bar, pct*100)
	switch {
	case pct >= 0.85:
		return s.red(label)
	case pct >= 0.70:
		return s.yellow(label)
	default:
		return s.green(label)
	}
}
