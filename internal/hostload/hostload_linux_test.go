//go:build linux

package hostload

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseLinux(t *testing.T) {
	const (
		okLoadavg = "13.456 10.20 9.80 3/1234 56789\n"
		okStat4   = "cpu  100 0 50 900 0 0 0 0 0 0\ncpu0 10 0 5 90 0 0 0 0 0 0\ncpu1 20 0 10 80 0 0 0 0 0 0\ncpu2 30 0 15 70 0 0 0 0 0 0\ncpu3 40 0 20 60 0 0 0 0 0 0\nintr 12345\n"
		okMeminfo = "MemTotal:       16000000 kB\nMemFree:         1000000 kB\nMemAvailable:   14720000 kB\n"
		okStat2   = "cpu  30 0 10 160 0 0 0 0 0 0\ncpu0 10 0 5 80 0 0 0 0 0 0\ncpu1 20 0 5 80 0 0 0 0 0 0\n"
	)

	var stat128 strings.Builder
	stat128.WriteString("cpu  100 0 50 900 0 0 0 0 0 0\n")
	for i := 0; i < 128; i++ {
		fmt.Fprintf(&stat128, "cpu%d 10 0 5 90 0 0 0 0 0 0\n", i)
	}

	cases := []struct {
		name    string
		loadavg string
		stat    string
		meminfo string
		want    Sample
		wantErr bool
	}{
		{
			name:    "normal proc files",
			loadavg: okLoadavg,
			stat:    okStat4,
			meminfo: okMeminfo,
			want:    Sample{Load1: 13.46, CPUs: 4, MemAvailableRatio: 0.92},
		},
		{
			name:    "normal with rounded load and memory ratio",
			loadavg: "0.126 0.20 0.30 1/100 200\n",
			stat:    okStat2,
			meminfo: "MemTotal: 3000 kB\nMemAvailable: 1000 kB\n",
			want:    Sample{Load1: 0.13, CPUs: 2, MemAvailableRatio: 0.333},
		},
		{
			name:    "normal 128 CPUs and memory ratio clamped to one",
			loadavg: "3.204 2.00 1.00 1/200 300\n",
			stat:    stat128.String(),
			meminfo: "MemTotal: 2000 kB\nMemAvailable: 5000 kB\n",
			want:    Sample{Load1: 3.2, CPUs: 128, MemAvailableRatio: 1},
		},
		{
			name:    "missing MemAvailable",
			loadavg: okLoadavg,
			stat:    okStat4,
			meminfo: "MemTotal: 16000000 kB\nMemFree: 1000000 kB\n",
			wantErr: true,
		},
		{
			name:    "malformed loadavg",
			loadavg: "12.3.4 0.20 0.30 1/100 200\n",
			stat:    okStat4,
			meminfo: okMeminfo,
			wantErr: true,
		},
		{
			name:    "stat without cpuN lines",
			loadavg: okLoadavg,
			stat:    "cpu  100 0 50 900 0 0 0 0 0 0\nintr 12345\n",
			meminfo: okMeminfo,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			load1, loadErr := parseLoad1(tc.loadavg)
			cpus, cpuErr := parseOnlineCPUs(tc.stat)
			ratio, memoryErr := parseMemAvailableRatio(tc.meminfo)
			err := errors.Join(loadErr, cpuErr, memoryErr)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := Sample{Load1: load1, CPUs: cpus, MemAvailableRatio: ratio}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
