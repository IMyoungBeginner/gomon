// Package config 负责命令行、环境变量与 JSON 配置文件的合并、校验及密码校验。
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DiskRule 磁盘发现规则，Exclude 为正则表达式，匹配挂载点时跳过。
type DiskRule struct {
	Exclude []string `json:"exclude"`
}

// NetRule 网络采集与探测规则。Exclude 为正则，匹配网卡名时排除出聚合速率；
// STUNServers 用于 NAT 类型探测，配置为空数组表示关闭外部探测。
type NetRule struct {
	Exclude     []string `json:"exclude"`
	STUNServers []string `json:"stun_servers"`
}

// AlertRule 告警规则。Metric 支持 cpu/mem/disk/load，Op 支持 > >= < <=。
// For 为条件持续秒数，Cooldown 为同一规则重复通知的最小间隔秒数。
type AlertRule struct {
	Name      string  `json:"name"`
	Metric    string  `json:"metric"`
	Mount     string  `json:"mount"`
	Probe     string  `json:"probe"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	For       int     `json:"for"`
	Cooldown  int     `json:"cooldown"`
	Severity  string  `json:"severity"`
}

// AlertWebhook 告警通知地址，Type 支持 generic 与 feishu。
type AlertWebhook struct {
	URL  string `json:"url"`
	Type string `json:"type"`
}

// LogFile 日志白名单条目，只有配置中的文件可被读取。
type LogFile struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// LogConfig 日志查看配置。
type LogConfig struct {
	Files []LogFile `json:"files"`
	Lines int       `json:"lines"`
}

// ProbeTarget 拨测目标。Type 支持 http 与 tcp。
type ProbeTarget struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Target       string `json:"target"`
	ExpectStatus int    `json:"expect_status"`
	Timeout      int    `json:"timeout"`
}

// ProbeRule 拨测配置，所有目标按同一间隔轮询。
type ProbeRule struct {
	Interval int           `json:"interval"`
	Targets  []ProbeTarget `json:"targets"`
}

// AlertRuleSet 告警配置。
type AlertRuleSet struct {
	Rules   []AlertRule  `json:"rules"`
	Webhook AlertWebhook `json:"webhook"`
	History int          `json:"history"`
}

// Config 运行配置。加载优先级：命令行 > 环境变量 > 配置文件 > 默认值。
type Config struct {
	Host         string       `json:"host"`
	Port         int          `json:"port"`
	User         string       `json:"user"`
	PasswordHash string       `json:"password_hash"`
	Salt         string       `json:"salt"`
	Interval     int          `json:"interval"`
	ProcInterval int          `json:"proc_interval"`
	DiskInterval int          `json:"disk_interval"`
	ProcLimit    int          `json:"proc_limit"`
	TrustProxy   bool         `json:"trust_proxy"`
	DockerSocket string       `json:"docker_socket"`
	Disk         DiskRule     `json:"disk"`
	Net          NetRule      `json:"net"`
	Services     []string     `json:"services"`
	Alerts       AlertRuleSet `json:"alerts"`
	Probes       ProbeRule    `json:"probes"`
	Logs         LogConfig    `json:"logs"`

	// AllowDestructive 控制删除容器/镜像等危险操作，默认关闭。
	AllowDestructive bool `json:"allow_destructive"`
	// SessionTTL 为登录会话有效期（分钟），默认 720。
	SessionTTL int `json:"session_ttl"`

	// 仅运行时使用，不落盘。
	Password   string `json:"-"`
	Insecure   bool   `json:"-"`
	Once       bool   `json:"-"`
	ShowVer    bool   `json:"-"`
	ConfigPath string `json:"-"`
	Version    string `json:"-"`
}

func defaults() *Config {
	return &Config{
		Host:         "127.0.0.1",
		Port:         8080,
		User:         "admin",
		Interval:     5,
		ProcInterval: 10,
		DiskInterval: 15,
		ProcLimit:    30,
		DockerSocket: "/var/run/docker.sock",
		SessionTTL:   720,
		Net:          NetRule{Exclude: []string{"^lo$"}, STUNServers: defaultSTUNServers()},
		Alerts: AlertRuleSet{
			Rules:   defaultAlertRules(),
			History: 200,
		},
		Probes: ProbeRule{Interval: 30},
		Logs:   LogConfig{Lines: 200},
	}
}

// defaultSTUNServers 提供可用于 NAT 类型探测的标准 STUN 服务器。
func defaultSTUNServers() []string {
	return []string{
		"stun.miwifi.com:3478",
		"stun.chat.bilibili.com:3478",
		"stun.l.google.com:19302",
	}
}

// defaultAlertRules 提供开箱可用的基础规则，可在配置文件 alerts.rules 中整体覆盖。
func defaultAlertRules() []AlertRule {
	return []AlertRule{
		{Name: "CPU 使用率", Metric: "cpu", Op: ">", Threshold: 90, For: 60, Cooldown: 600, Severity: "warning"},
		{Name: "内存使用率", Metric: "mem", Op: ">", Threshold: 90, For: 60, Cooldown: 600, Severity: "warning"},
		{Name: "磁盘使用率", Metric: "disk", Op: ">", Threshold: 85, For: 60, Cooldown: 1800, Severity: "warning"},
	}
}

// Load 解析参数并完成配置校验。
func Load(args []string) (*Config, error) {
	fs := flag.NewFlagSet("gomon", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		cfgPath      = fs.String("config", "", "JSON 配置文件路径")
		host         = fs.String("host", "", "监听地址，默认 127.0.0.1")
		port         = fs.Int("port", 0, "监听端口，默认 8080")
		user         = fs.String("user", "", "Basic Auth 用户名，默认 admin")
		password     = fs.String("password", "", "Basic Auth 密码，优先于配置文件")
		interval     = fs.Int("interval", 0, "基础指标采样间隔（秒），默认 5")
		procInterval = fs.Int("proc-interval", 0, "进程采样间隔（秒），默认 10")
		diskInterval = fs.Int("disk-interval", 0, "磁盘采样间隔（秒），默认 15")
		procLimit    = fs.Int("proc-limit", 0, "进程列表默认条数，默认 30")
		dockerSocket = fs.String("docker-socket", "", "Docker Engine unix socket 路径，默认 /var/run/docker.sock")
		services     = fs.String("services", "", "逗号分隔的 systemd 单元列表，如 nginx.service,ssh.service")
		trustProxy   = fs.Bool("trust-proxy", false, "信任 X-Forwarded-For，仅在反向代理后开启")
		insecure     = fs.Bool("insecure", false, "允许无密码监听非回环地址（不推荐）")
		once         = fs.Bool("once", false, "打印一次采样结果后退出")
		showVer      = fs.Bool("version", false, "打印版本号后退出")

		allowDestructive = fs.Bool("allow-destructive", false, "允许删除容器/镜像等危险操作")
		sessionTTL       = fs.Int("session-ttl", 0, "登录会话有效期（分钟），默认 720")
		stunServers      = fs.String("stun-servers", "", "逗号分隔的 STUN 服务器，none 表示关闭 NAT 探测")
	)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	cfg := defaults()
	if *cfgPath != "" {
		if err := loadFile(cfg, *cfgPath); err != nil {
			return nil, err
		}
		cfg.ConfigPath = *cfgPath
	}
	applyEnv(cfg)

	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["host"] {
		cfg.Host = *host
	}
	if set["port"] {
		cfg.Port = *port
	}
	if set["user"] {
		cfg.User = *user
	}
	if set["password"] {
		cfg.Password = *password
	}
	if set["interval"] {
		cfg.Interval = *interval
	}
	if set["proc-interval"] {
		cfg.ProcInterval = *procInterval
	}
	if set["disk-interval"] {
		cfg.DiskInterval = *diskInterval
	}
	if set["proc-limit"] {
		cfg.ProcLimit = *procLimit
	}
	if set["docker-socket"] {
		cfg.DockerSocket = *dockerSocket
	}
	if set["services"] {
		cfg.Services = splitList(*services)
	}
	if set["trust-proxy"] {
		cfg.TrustProxy = *trustProxy
	}
	if set["allow-destructive"] {
		cfg.AllowDestructive = *allowDestructive
	}
	if set["session-ttl"] {
		cfg.SessionTTL = *sessionTTL
	}
	if set["stun-servers"] {
		cfg.Net.STUNServers = parseSTUNList(*stunServers)
	}
	cfg.Insecure = *insecure
	cfg.Once = *once
	cfg.ShowVer = *showVer

	if err := cfg.finalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadFile(cfg *Config, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %w", err)
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return fmt.Errorf("解析配置文件失败: %w", err)
	}
	return nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("GOMON_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("GOMON_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			cfg.Port = p
		}
	}
	if v := os.Getenv("GOMON_USER"); v != "" {
		cfg.User = v
	}
	if v := os.Getenv("GOMON_PASSWORD"); v != "" {
		cfg.Password = v
	}
	if v := os.Getenv("GOMON_TRUST_PROXY"); v == "1" || strings.EqualFold(v, "true") {
		cfg.TrustProxy = true
	}
	if v := os.Getenv("GOMON_DOCKER_SOCKET"); v != "" {
		cfg.DockerSocket = v
	}
	if v := os.Getenv("GOMON_SERVICES"); v != "" {
		cfg.Services = splitList(v)
	}
	if v := os.Getenv("GOMON_ALLOW_DESTRUCTIVE"); v == "1" || strings.EqualFold(v, "true") {
		cfg.AllowDestructive = true
	}
	if v := os.Getenv("GOMON_SESSION_TTL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.SessionTTL = n
		}
	}
	if v := os.Getenv("GOMON_STUN_SERVERS"); v != "" {
		cfg.Net.STUNServers = parseSTUNList(v)
	}
}

// parseSTUNList 解析 STUN 服务列表，none/- 表示显式关闭。
func parseSTUNList(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if s == "-" || strings.EqualFold(s, "none") {
		return []string{}
	}
	return splitList(s)
}

// splitList 处理逗号分隔的列表，去空格、去空项、去重。
func splitList(s string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return out
}

func (c *Config) finalize() error {
	c.Interval = clamp(c.Interval, 2, 60)
	c.ProcInterval = clamp(c.ProcInterval, 5, 300)
	c.DiskInterval = clamp(c.DiskInterval, 5, 600)
	c.ProcLimit = clamp(c.ProcLimit, 1, 100)
	c.SessionTTL = clamp(c.SessionTTL, 5, 43200)
	if c.Net.Exclude == nil {
		c.Net.Exclude = []string{"^lo$"}
	}
	for _, p := range c.Net.Exclude {
		if _, err := regexp.Compile(p); err != nil {
			return fmt.Errorf("net.exclude 正则无效 %q: %w", p, err)
		}
	}
	if c.Net.STUNServers == nil {
		c.Net.STUNServers = defaultSTUNServers()
	}
	stun := make([]string, 0, len(c.Net.STUNServers))
	seenSTUN := map[string]bool{}
	for _, s := range c.Net.STUNServers {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, ":") {
			s = net.JoinHostPort(s, "3478")
		}
		if _, _, err := net.SplitHostPort(s); err != nil {
			return fmt.Errorf("net.stun_servers 地址无效 %q: %w", s, err)
		}
		if seenSTUN[s] {
			continue
		}
		seenSTUN[s] = true
		stun = append(stun, s)
	}
	c.Net.STUNServers = stun
	c.Services = splitList(strings.Join(c.Services, ","))
	if err := c.Alerts.normalize(); err != nil {
		return err
	}
	if err := c.Probes.normalize(); err != nil {
		return err
	}
	if err := c.Logs.normalize(); err != nil {
		return err
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("端口无效: %d", c.Port)
	}
	if c.User == "" {
		c.User = "admin"
	}
	if c.DockerSocket == "" {
		c.DockerSocket = "/var/run/docker.sock"
	}
	if c.Password != "" {
		salt, err := randomHex(16)
		if err != nil {
			return fmt.Errorf("生成随机盐失败: %w", err)
		}
		c.Salt = salt
		c.PasswordHash = HashPassword(salt, c.Password)
		c.Password = ""
	}
	if c.PasswordHash != "" && c.Salt == "" {
		return errors.New("配置包含 password_hash 但缺少 salt")
	}
	if !c.AuthEnabled() && !c.Insecure && !isLoopback(c.Host) {
		return fmt.Errorf("拒绝在非回环地址 %s 上无密码启动；请使用 --password 或确认风险后加 --insecure", c.Host)
	}
	return nil
}

// HashPassword 返回 sha256(salt+password) 的十六进制摘要，与 install.sh 中的实现保持一致。
func HashPassword(salt, password string) string {
	sum := sha256.Sum256([]byte(salt + password))
	return hex.EncodeToString(sum[:])
}

// AuthEnabled 是否启用了密码认证。
func (c *Config) AuthEnabled() bool { return c.PasswordHash != "" }

// Verify 使用常量时间比较校验用户名与密码。
func (c *Config) Verify(user, password string) bool {
	if !c.AuthEnabled() {
		return true
	}
	if subtle.ConstantTimeCompare([]byte(user), []byte(c.User)) != 1 {
		return false
	}
	got := HashPassword(c.Salt, password)
	return subtle.ConstantTimeCompare([]byte(got), []byte(c.PasswordHash)) == 1
}

// ListenAddr 返回 host:port 形式监听地址。
func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

func isLoopback(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// normalize 校验并补全告警配置，任何非法规则都会导致启动失败。
func (a *AlertRuleSet) normalize() error {
	if a.History <= 0 {
		a.History = 200
	}
	if a.History > 2000 {
		a.History = 2000
	}
	switch strings.ToLower(a.Webhook.Type) {
	case "", "generic":
		a.Webhook.Type = "generic"
	case "feishu":
		a.Webhook.Type = "feishu"
	default:
		return fmt.Errorf("alerts.webhook.type 仅支持 generic 或 feishu，当前为 %q", a.Webhook.Type)
	}
	if a.Webhook.URL != "" &&
		!strings.HasPrefix(a.Webhook.URL, "http://") &&
		!strings.HasPrefix(a.Webhook.URL, "https://") {
		return errors.New("alerts.webhook.url 必须以 http:// 或 https:// 开头")
	}
	for i := range a.Rules {
		r := &a.Rules[i]
		switch r.Metric {
		case "cpu", "mem", "disk", "load":
		case "probe":
			if r.Probe == "" {
				return fmt.Errorf("alerts.rules[%d] 使用 probe 指标时必须指定 probe 名称", i)
			}
		default:
			return fmt.Errorf("alerts.rules[%d].metric 无效: %q", i, r.Metric)
		}
		if r.Op == "" {
			r.Op = ">"
		}
		switch r.Op {
		case ">", ">=", "<", "<=":
		default:
			return fmt.Errorf("alerts.rules[%d].op 无效: %q", i, r.Op)
		}
		if r.Severity == "" {
			r.Severity = "warning"
		}
		if r.Severity != "warning" && r.Severity != "critical" {
			return fmt.Errorf("alerts.rules[%d].severity 仅支持 warning 或 critical", i)
		}
		r.For = clamp(r.For, 0, 3600)
		r.Cooldown = clamp(r.Cooldown, 0, 86400)
		if r.Name == "" {
			if r.Metric == "probe" {
				r.Name = r.Probe + " 拨测"
			} else {
				r.Name = metricLabel(r.Metric)
			}
		}
	}
	return nil
}

// normalize 校验拨测目标并补全默认值。
func (p *ProbeRule) normalize() error {
	p.Interval = clamp(p.Interval, 10, 3600)
	for i := range p.Targets {
		t := &p.Targets[i]
		switch t.Type {
		case "", "http":
			t.Type = "http"
		case "tcp":
		default:
			return fmt.Errorf("probes.targets[%d].type 仅支持 http 或 tcp", i)
		}
		if t.Target == "" {
			return fmt.Errorf("probes.targets[%d].target 不能为空", i)
		}
		if t.Type == "http" &&
			!strings.HasPrefix(t.Target, "http://") &&
			!strings.HasPrefix(t.Target, "https://") {
			return fmt.Errorf("probes.targets[%d].target 必须是 http(s) URL", i)
		}
		if t.Timeout == 0 {
			t.Timeout = 5
		}
		t.Timeout = clamp(t.Timeout, 1, 30)
		if t.Name == "" {
			t.Name = t.Target
		}
	}
	return nil
}

// defaultLogFiles 按发行版常见路径自动发现系统日志：syslog/messages、内核、认证。
// 仅保留真实存在的文件；配置文件显式设置 logs.files 时（包括空数组）不再探测。
func defaultLogFiles() []LogFile {
	candidates := []LogFile{
		{Name: "syslog", Path: "/var/log/syslog"},
		{Name: "messages", Path: "/var/log/messages"},
		{Name: "kernel", Path: "/var/log/kern.log"},
		{Name: "auth", Path: "/var/log/auth.log"},
		{Name: "secure", Path: "/var/log/secure"},
	}
	out := make([]LogFile, 0, len(candidates))
	for _, f := range candidates {
		if st, err := os.Stat(f.Path); err == nil && !st.IsDir() {
			out = append(out, f)
		}
	}
	return out
}

// normalize 校验日志白名单：只允许绝对路径，名称必须唯一。
func (l *LogConfig) normalize() error {
	if l.Lines == 0 {
		l.Lines = 200
	}
	l.Lines = clamp(l.Lines, 20, 2000)
	if l.Files == nil {
		l.Files = defaultLogFiles()
	}
	seen := map[string]bool{}
	for i := range l.Files {
		f := &l.Files[i]
		if f.Path == "" {
			return fmt.Errorf("logs.files[%d].path 不能为空", i)
		}
		if !filepath.IsAbs(f.Path) {
			return fmt.Errorf("logs.files[%d].path 必须是绝对路径: %q", i, f.Path)
		}
		f.Path = filepath.Clean(f.Path)
		if f.Name == "" {
			f.Name = filepath.Base(f.Path)
		}
		if seen[f.Name] {
			return fmt.Errorf("logs.files[%d].name 重复: %q", i, f.Name)
		}
		seen[f.Name] = true
	}
	return nil
}

func metricLabel(metric string) string {
	switch metric {
	case "cpu":
		return "CPU 使用率"
	case "mem":
		return "内存使用率"
	case "disk":
		return "磁盘使用率"
	case "load":
		return "系统负载"
	}
	return metric
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
