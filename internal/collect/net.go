// 网卡吞吐采集：读取 /proc/net/dev，按两次采样的时间差计算各网卡的收发速率。
//
// 同时维护每张网卡的历史峰值（peaks），并在快照中附带公网 IP 与 NAT 状态。
// config 中被排除的网卡不计入聚合速率，但仍保留在明细里并标记 Excluded。
package collect

import (
	"bufio"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomon/internal/model"
)

type netCounters struct {
	rx     uint64
	tx     uint64
	rxErr  uint64
	txErr  uint64
	rxDrop uint64
	txDrop uint64
}

type netPeak struct {
	rx float64
	tx float64
}

// netSampler 读取 /proc/net/dev，按两次采样的时间差计算速率。
// Exclude 中的网卡不参与聚合，但仍保留在明细里并标记 Excluded。
type netSampler struct {
	prev    map[string]netCounters
	at      time.Time
	exclude []*regexp.Regexp
	peaks   map[string]netPeak
	static  *netDetail
	mu      sync.Mutex
	last    model.Net
}

func (s *netSampler) sample(now time.Time) model.Net {
	out := model.Net{Ifaces: map[string]model.NetIf{}, PublicIPs: []model.PublicIP{}}
	cur := map[string]netCounters{}

	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return out
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		fields := strings.Fields(line[i+1:])
		if name == "" || len(fields) < 16 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)
		rxErr, _ := strconv.ParseUint(fields[2], 10, 64)
		rxDrop, _ := strconv.ParseUint(fields[3], 10, 64)
		txErr, _ := strconv.ParseUint(fields[10], 10, 64)
		txDrop, _ := strconv.ParseUint(fields[11], 10, 64)
		cur[name] = netCounters{rx: rx, tx: tx, rxErr: rxErr, txErr: txErr, rxDrop: rxDrop, txDrop: txDrop}
	}

	static := map[string]ifaceStatic{}
	if s.static != nil {
		static = s.static.ifacesSnapshot(now)
	}
	out.PublicIPs = publicIPsFromIfaces(static)
	if s.peaks == nil {
		s.peaks = map[string]netPeak{}
	}

	elapsed := now.Sub(s.at).Seconds()
	for name, c := range cur {
		iface := model.NetIf{
			Name:    name,
			RxTotal: c.rx, TxTotal: c.tx,
			RxErr: c.rxErr, TxErr: c.txErr,
			RxDrop: c.rxDrop, TxDrop: c.txDrop,
			Speed: -1, RxUtil: -1, TxUtil: -1,
		}
		if st, ok := static[name]; ok {
			iface.State = st.state
			iface.MAC = st.mac
			iface.MTU = st.mtu
			iface.Speed = st.speed
			iface.Addrs = st.addrs
		}
		if p, ok := s.prev[name]; ok && elapsed > 0 {
			if c.rx >= p.rx {
				iface.RxRate = float64(c.rx-p.rx) / elapsed
			}
			if c.tx >= p.tx {
				iface.TxRate = float64(c.tx-p.tx) / elapsed
			}
		}

		peak := s.peaks[name]
		if iface.RxRate > peak.rx {
			peak.rx = iface.RxRate
		}
		if iface.TxRate > peak.tx {
			peak.tx = iface.TxRate
		}
		s.peaks[name] = peak
		iface.RxPeak = peak.rx
		iface.TxPeak = peak.tx

		if iface.Speed > 0 {
			capacity := float64(iface.Speed) * 125000 // Mbps -> 字节/秒
			iface.RxUtil = iface.RxRate / capacity * 100
			iface.TxUtil = iface.TxRate / capacity * 100
		}

		iface.Excluded = s.excluded(name)
		if !iface.Excluded {
			out.RxRate += iface.RxRate
			out.TxRate += iface.TxRate
			out.RxTotal += c.rx
			out.TxTotal += c.tx
		}
		out.Ifaces[name] = iface
	}

	s.prev = cur
	s.at = now
	s.mu.Lock()
	s.last = out
	s.mu.Unlock()
	return out
}

// Last 返回最近一次采样结果，供网络页合并慢变信息；map 只读不修改。
func (s *netSampler) Last() model.Net {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *netSampler) excluded(name string) bool {
	for _, re := range s.exclude {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}
