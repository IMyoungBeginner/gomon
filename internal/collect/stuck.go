// 进程卡死（疑似死锁）判定。Linux 没有死锁查询接口，因此由纯函数 judgeStuck
// 依据「状态位 + 持续时长 + /proc/<pid>/wchan 等待点 + /proc/locks 锁等待」推断：
// 非 D 状态一律不判，D 状态需达到时长阈值（等锁 5 秒 / 单纯 D 状态 60 秒）才判定。
//
// 判定逻辑只允许写在本文件，前端与 health 包只能消费 model.Proc.Stuck / StuckReason。
package collect

import (
	"os"
	"strconv"
	"strings"
)

// 卡死判定阈值：进程连续处于 D 状态（不可中断睡眠）达到该秒数即视为疑似卡死。
const stuckStateSeconds = 60

// 疑似死锁的等待点特征。内核在等待不可中断的锁时会把 wchan 置为这些符号。
var stuckWaitHints = []string{
	"futex_wait", "futex_wait_queue", "futex_wait_queue_me",
	"mutex_lock", "mutex_lock_nested", "mutex_lock_killable", "mutex_lock_contended",
	"rwsem", "down_read", "down_write",
	"lock_sock", "lock_sock_nested",
	"wait_for_completion", "wait_for_completion_interruptible",
	"pipe_read", "pipe_wait",
}

// stuckVerdict 是死锁判定的结论。
type stuckVerdict struct {
	Stuck  bool
	Reason string
}

// judgeStuck 依据状态、状态持续时长与内核等待点判断进程是否疑似卡死。
// 只有「长期 D 状态」或「D 状态且在等锁」才判定卡死，避免把正常 IO 等待误报为死锁。
func judgeStuck(state string, stateSec int64, waitChan string) stuckVerdict {
	// 非 D 状态不判卡死：S 状态在等 IO 是常态，R 状态说明正在运行。
	if state != "D" {
		return stuckVerdict{}
	}
	hint := waitHint(waitChan)
	switch {
	case hint != "" && stateSec >= 5:
		// 已在锁上等待，且持续一段时间，多半是真的互等。
		return stuckVerdict{Stuck: true, Reason: "D 状态等待内核锁 " + hint + " 持续 " + fmtDur(stateSec)}
	case stateSec >= stuckStateSeconds:
		return stuckVerdict{Stuck: true, Reason: "D 状态（不可中断睡眠）持续 " + fmtDur(stateSec)}
	default:
		return stuckVerdict{}
	}
}

// waitHint 判断等待点是否属于锁等待，返回便于展示的等待点名称。
func waitHint(waitChan string) string {
	w := strings.TrimSpace(waitChan)
	if w == "" || w == "0" {
		return ""
	}
	for _, hint := range stuckWaitHints {
		if strings.Contains(w, hint) {
			return w
		}
	}
	return ""
}

// fmtDur 把秒数格式化为简短的中文时长。
func fmtDur(sec int64) string {
	if sec <= 0 {
		return "0 秒"
	}
	if sec < 60 {
		return strconv.FormatInt(sec, 10) + " 秒"
	}
	if sec < 3600 {
		return strconv.FormatInt(sec/60, 10) + " 分 " + strconv.FormatInt(sec%60, 10) + " 秒"
	}
	return strconv.FormatInt(sec/3600, 10) + " 小时 " + strconv.FormatInt((sec%3600)/60, 10) + " 分"
}

// readWaitChan 读取进程的内核等待点。读取失败或正在运行（值为 0）时返回空字符串。
func readWaitChan(base string) string {
	raw, err := os.ReadFile(base + "/wchan")
	if err != nil {
		return ""
	}
	w := strings.TrimSpace(string(raw))
	if w == "0" {
		return ""
	}
	return w
}

// readLockWaiters 读取 /proc/locks 中正在等待文件锁的进程 PID 集合。
func readLockWaiters() map[int]bool {
	raw, err := os.ReadFile("/proc/locks")
	if err != nil {
		return map[int]bool{}
	}
	waiters := map[int]bool{}
	for _, lk := range parseLocks(string(raw)) {
		if lk.waiting {
			waiters[lk.pid] = true
		}
	}
	return waiters
}

// lockEntry 描述 /proc/locks 中的一条锁记录。
type lockEntry struct {
	id      string // 锁标识，同一锁的持有者与等待者共享该标识
	pid     int    // 持锁或等待锁的进程 PID
	waiting bool   // 是否为等待记录（行首含 "->"）
}

// parseLocks 解析 /proc/locks 内容。
// 形如 "2: POSIX  ADVISORY  WRITE 2458576 ..." 为持锁记录，
// 形如 "2: -> POSIX  ADVISORY  WRITE 2458576 ..." 为等待记录。
func parseLocks(raw string) []lockEntry {
	var entries []lockEntry
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		waiting := strings.Contains(line, "->")
		fields := strings.Fields(strings.Replace(line, "->", " ", 1))
		if len(fields) < 5 {
			continue
		}
		id := strings.TrimSuffix(fields[0], ":")
		pid, err := strconv.Atoi(fields[4])
		if err != nil || pid <= 0 {
			continue
		}
		entries = append(entries, lockEntry{id: id, pid: pid, waiting: waiting})
	}
	return entries
}

// lockHolders 返回等待指定进程所持锁的进程 PID 列表。
// /proc/locks 中同一锁标识的持锁行与等待行成对出现，据此找出互等关系。
func lockHolders(base string) []int {
	raw, err := os.ReadFile("/proc/locks")
	if err != nil {
		return nil
	}
	entries := parseLocks(string(raw))

	// 收集目标进程持有的锁标识。
	held := map[string]bool{}
	for _, lk := range entries {
		if !lk.waiting && lk.pid == procPID(base) {
			held[lk.id] = true
		}
	}
	if len(held) == 0 {
		return nil
	}

	var holders []int
	seen := map[int]bool{}
	for _, lk := range entries {
		if lk.waiting && held[lk.id] && !seen[lk.pid] {
			seen[lk.pid] = true
			holders = append(holders, lk.pid)
		}
	}
	return holders
}

// procPID 从 /proc/<pid> 路径中取出 PID。
func procPID(base string) int {
	pid, err := strconv.Atoi(strings.TrimPrefix(base, "/proc/"))
	if err != nil {
		return 0
	}
	return pid
}
