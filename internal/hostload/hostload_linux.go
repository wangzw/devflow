//go:build linux

package hostload

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var cpuLinePattern = regexp.MustCompile(`^cpu[0-9]+$`)

// System returns the Linux sampler backed by /proc.
func System() Sampler {
	return systemSampler{}
}

type systemSampler struct{}

func (systemSampler) Sample() (Sample, error) {
	loadavg, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return Sample{}, fmt.Errorf("read /proc/loadavg: %w", err)
	}
	load1, err := parseLoad1(string(loadavg))
	if err != nil {
		return Sample{}, err
	}
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return Sample{}, fmt.Errorf("read /proc/stat: %w", err)
	}
	cpus, err := parseOnlineCPUs(string(stat))
	if err != nil {
		return Sample{}, err
	}
	meminfo, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Sample{}, fmt.Errorf("read /proc/meminfo: %w", err)
	}
	ratio, err := parseMemAvailableRatio(string(meminfo))
	if err != nil {
		return Sample{}, err
	}
	return Sample{Load1: load1, CPUs: cpus, MemAvailableRatio: ratio}, nil
}

func parseLoad1(content string) (float64, error) {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return 0, fmt.Errorf("parse /proc/loadavg: empty content")
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, fmt.Errorf("parse /proc/loadavg: invalid first field %q", fields[0])
	}
	return roundLoad(value), nil
}

func parseOnlineCPUs(content string) (int, error) {
	count := 0
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if cpuLinePattern.MatchString(fields[0]) {
			count++
		}
	}
	if count <= 0 {
		return 0, fmt.Errorf("parse /proc/stat: no online CPU lines")
	}
	return count, nil
}

func parseMemAvailableRatio(content string) (float64, error) {
	var total, available float64
	var hasTotal, hasAvailable bool
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "MemTotal:", "MemAvailable:":
			if len(fields) < 2 {
				return 0, fmt.Errorf("parse /proc/meminfo: %s has no value", fields[0])
			}
			value, err := parseMeminfoValue(fields[1])
			if err != nil {
				return 0, err
			}
			if fields[0] == "MemTotal:" {
				total, hasTotal = value, true
			} else {
				available, hasAvailable = value, true
			}
		}
	}
	if !hasTotal || total <= 0 {
		return 0, fmt.Errorf("parse /proc/meminfo: missing or invalid MemTotal")
	}
	if !hasAvailable {
		return 0, fmt.Errorf("parse /proc/meminfo: missing MemAvailable")
	}
	return clampRatio(available / total), nil
}

func parseMeminfoValue(raw string) (float64, error) {
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, fmt.Errorf("parse /proc/meminfo: invalid value %q", raw)
	}
	return value, nil
}
