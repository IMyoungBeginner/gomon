package collect

import (
	"strings"

	"gomon/internal/model"
)

type cpuTimes struct {
	total uint64
	idle  uint64
}

type cpuSampler struct {
	prev      cpuTimes
	prevCores []cpuTimes
}

func parseCPUTimes(fields []string) cpuTimes {
	var t cpuTimes
	for i, f := range fields {
		v := parseUint(f)
		if i < 8 {
			t.total += v
		}
		if i == 3 || i == 4 { // idle + iowait
			t.idle += v
		}
	}
	return t
}

func cpuPct(prev, cur cpuTimes) float64 {
	if prev.total == 0 || cur.total <= prev.total {
		return 0
	}
	dt := float64(cur.total - prev.total)
	di := float64(sub(cur.idle, prev.idle))
	p := 100 * (1 - di/dt)
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return round1(p)
}

// sample 读取 /proc/stat，返回总使用率与逐核使用率。
func (s *cpuSampler) sample() (model.CPU, error) {
	lines, err := readLines("/proc/stat")
	if err != nil {
		return model.CPU{}, err
	}
	var out model.CPU
	var cores []cpuTimes
	for _, line := range lines {
		if !strings.HasPrefix(line, "cpu") {
			break
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		if fields[0] == "cpu" {
			cur := parseCPUTimes(fields[1:])
			out.Pct = cpuPct(s.prev, cur)
			s.prev = cur
			continue
		}
		cores = append(cores, parseCPUTimes(fields[1:]))
	}

	if len(s.prevCores) == len(cores) && len(cores) > 0 {
		out.Cores = make([]float64, len(cores))
		for i := range cores {
			out.Cores[i] = cpuPct(s.prevCores[i], cores[i])
		}
	} else {
		out.Cores = make([]float64, len(cores))
	}
	s.prevCores = cores
	return out, nil
}
