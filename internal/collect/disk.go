// 磁盘采集：发现真实块设备并统计容量、inode 与读写速率。
//
// 容量来自 Statfs，速率来自 /proc/diskstats 的累计计数差值（diskIOSampler 保存上次计数）。
// 只保留真实块设备上的常见文件系统（fsAllowed），虚拟文件系统与 loop 设备被忽略，
// 并通过 config 的排除正则（exclude）过滤指定挂载路径。
package collect

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gomon/internal/model"
)

// fsAllowed 只统计真实块设备常见文件系统，虚拟文件系统一律忽略。
var fsAllowed = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true,
	"zfs": true, "f2fs": true, "jfs": true, "reiserfs": true,
	"vfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true,
}

const maxDisks = 12

// sectorSize 是 /proc/diskstats 的固定扇区大小，与设备实际扇区无关。
const sectorSize = 512

type diskCounter struct {
	reads          uint64
	sectorsRead    uint64
	writes         uint64
	sectorsWritten uint64
	ioMs           uint64
}

type diskIO struct {
	readRate  float64
	writeRate float64
	readIOPS  float64
	writeIOPS float64
	util      float64
}

// diskIOSampler 保存上一次 /proc/diskstats 计数，用差值计算速率。
type diskIOSampler struct {
	prev map[string]diskCounter
	at   time.Time
}

func (s *diskIOSampler) sample(now time.Time) map[string]diskIO {
	out := map[string]diskIO{}
	cur, err := readDiskstats()
	if err != nil {
		return out
	}
	elapsedMs := now.Sub(s.at).Milliseconds()
	for name, c := range cur {
		io := diskIO{}
		if p, ok := s.prev[name]; ok && elapsedMs > 0 {
			secs := float64(elapsedMs) / 1000
			if c.sectorsRead >= p.sectorsRead {
				io.readRate = float64(c.sectorsRead-p.sectorsRead) * sectorSize / secs
			}
			if c.sectorsWritten >= p.sectorsWritten {
				io.writeRate = float64(c.sectorsWritten-p.sectorsWritten) * sectorSize / secs
			}
			if c.reads >= p.reads {
				io.readIOPS = float64(c.reads-p.reads) / secs
			}
			if c.writes >= p.writes {
				io.writeIOPS = float64(c.writes-p.writes) / secs
			}
			if c.ioMs >= p.ioMs {
				io.util = float64(c.ioMs-p.ioMs) / float64(elapsedMs) * 100
				if io.util > 100 {
					io.util = 100
				}
			}
		}
		out[name] = io
	}
	s.prev = cur
	s.at = now
	return out
}

// readDiskstats 解析 /proc/diskstats，只保留有读写字段的设备。
func readDiskstats() (map[string]diskCounter, error) {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := map[string]diskCounter{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 14 {
			continue
		}
		out[fields[2]] = diskCounter{
			reads:          parseStatUint(fields[3]),
			sectorsRead:    parseStatUint(fields[5]),
			writes:         parseStatUint(fields[7]),
			sectorsWritten: parseStatUint(fields[9]),
			ioMs:           parseStatUint(fields[12]),
		}
	}
	return out, sc.Err()
}

func parseStatUint(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

func (c *Collector) sampleDisks() {
	ios := c.diskio.sample(time.Now())
	disks, err := discoverDisks(c.exclude, ios)
	if err != nil {
		log.Printf("磁盘采集失败: %v", err)
		return
	}
	c.disks = disks
}

// discoverDisks 从 /proc/self/mounts 发现真实块设备，按 fsid 去重（bind mount 只显示一次）。
func discoverDisks(exclude []*regexp.Regexp, ios map[string]diskIO) ([]model.Disk, error) {
	lines, err := readLines("/proc/self/mounts")
	if err != nil {
		return nil, err
	}

	type cand struct{ d model.Disk }
	var out []cand
	best := make(map[string]int)

	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		dev, mp, fs := unescapeMount(f[0]), unescapeMount(f[1]), f[2]
		if !strings.HasPrefix(dev, "/dev/") || !fsAllowed[fs] {
			continue
		}
		if strings.HasPrefix(dev, "/dev/loop") || strings.HasPrefix(dev, "/dev/ram") || strings.HasPrefix(dev, "/dev/sr") {
			continue
		}
		if excludedBy(exclude, mp) {
			continue
		}

		var st syscall.Statfs_t
		if err := syscall.Statfs(mp, &st); err != nil {
			continue
		}
		bsize := uint64(st.Bsize)
		total := bsize * st.Blocks
		if total == 0 {
			continue
		}
		d := model.Disk{
			Device:   dev,
			Mount:    mp,
			FSType:   fs,
			Total:    total,
			Used:     total - bsize*st.Bfree,
			Avail:    bsize * st.Bavail,
			Inodes:   st.Files,
			InodeUse: st.Files - st.Ffree,
		}
		d.Pct = round1(float64(d.Used) / float64(total) * 100)
		if d.Inodes > 0 {
			d.InodePct = round1(float64(d.InodeUse) / float64(d.Inodes) * 100)
		}
		if io, ok := lookupDiskIO(ios, dev); ok {
			d.ReadRate = round1(io.readRate)
			d.WriteRate = round1(io.writeRate)
			d.ReadIOPS = round1(io.readIOPS)
			d.WriteIOPS = round1(io.writeIOPS)
			d.Util = round1(io.util)
		}

		key := fmt.Sprintf("%v", st.Fsid)
		if idx, ok := best[key]; ok {
			if len(mp) < len(out[idx].d.Mount) {
				out[idx].d = d
			}
			continue
		}
		best[key] = len(out)
		out = append(out, cand{d: d})
	}

	sort.Slice(out, func(i, j int) bool {
		mi, mj := out[i].d.Mount, out[j].d.Mount
		if mi == mj {
			return false
		}
		if mi == "/" {
			return true
		}
		if mj == "/" {
			return false
		}
		return mi < mj
	})

	disks := make([]model.Disk, 0, len(out))
	for i, e := range out {
		if i >= maxDisks {
			break
		}
		disks = append(disks, e.d)
	}
	return disks, nil
}

func excludedBy(rules []*regexp.Regexp, path string) bool {
	for _, r := range rules {
		if r.MatchString(path) {
			return true
		}
	}
	return false
}

// lookupDiskIO 把挂载点设备映射到 diskstats 条目，分区自动回退到整盘。
func lookupDiskIO(ios map[string]diskIO, dev string) (diskIO, bool) {
	name := filepath.Base(dev)
	if real, err := filepath.EvalSymlinks(dev); err == nil {
		name = filepath.Base(real)
	}
	if v, ok := ios[name]; ok {
		return v, true
	}
	if parent := parentDevice(name); parent != "" {
		if v, ok := ios[parent]; ok {
			return v, true
		}
	}
	return diskIO{}, false
}

// parentDevice 去掉分区后缀：sda1→sda、nvme0n1p1→nvme0n1、mmcblk0p1→mmcblk0。
func parentDevice(name string) string {
	if strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk") {
		if i := strings.LastIndexByte(name, 'p'); i > 0 && allDigits(name[i+1:]) {
			return name[:i]
		}
		return ""
	}
	i := len(name)
	for i > 0 && name[i-1] >= '0' && name[i-1] <= '9' {
		i--
	}
	if i > 0 && i < len(name) {
		return name[:i]
	}
	return ""
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
