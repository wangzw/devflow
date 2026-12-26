//go:build darwin

package hostload

import (
	"encoding/binary"
	"fmt"

	"golang.org/x/sys/unix"
)

// System returns the macOS sampler backed by sysctl.
func System() Sampler {
	return systemSampler{}
}

type systemSampler struct{}

func (systemSampler) Sample() (Sample, error) {
	load1, err := loadAverage()
	if err != nil {
		return Sample{}, err
	}
	cpus, err := logicalCPUs()
	if err != nil {
		return Sample{}, err
	}
	ratio, err := memoryAvailableRatio()
	if err != nil {
		return Sample{}, err
	}
	return Sample{Load1: load1, CPUs: cpus, MemAvailableRatio: ratio}, nil
}

func loadAverage() (float64, error) {
	data, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return 0, fmt.Errorf("sysctl vm.loadavg: %w", err)
	}
	// Darwin's struct loadavg is { fixpt_t ldavg[3]; long fscale; }, 24 bytes on 64-bit targets.
	if len(data) < 24 {
		return 0, fmt.Errorf("sysctl vm.loadavg: short buffer of %d bytes", len(data))
	}
	ldavg0 := binary.LittleEndian.Uint32(data[0:4])
	fscale := int64(binary.LittleEndian.Uint64(data[16:24]))
	if fscale <= 0 {
		return 0, fmt.Errorf("sysctl vm.loadavg: invalid fscale %d", fscale)
	}
	return roundLoad(float64(ldavg0) / float64(fscale)), nil
}

func logicalCPUs() (int, error) {
	value, err := unix.SysctlUint32("hw.logicalcpu")
	if err != nil {
		return 0, fmt.Errorf("sysctl hw.logicalcpu: %w", err)
	}
	if value == 0 {
		return 0, fmt.Errorf("sysctl hw.logicalcpu: reported 0 CPUs")
	}
	return int(value), nil
}

func memoryAvailableRatio() (float64, error) {
	value, err := unix.SysctlUint32("kern.memorystatus_level")
	if err != nil {
		return 0, fmt.Errorf("sysctl kern.memorystatus_level: %w", err)
	}
	return clampRatio(float64(value) / 100), nil
}
