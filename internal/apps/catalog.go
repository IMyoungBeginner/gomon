// Package apps 维护内置的 Docker 应用目录。
// 目录完全固定：镜像、标签、端口、环境变量都由代码定义，
// 安装时只按目录创建容器，不接受用户输入拼接命令。
package apps

import (
	"fmt"
	"regexp"
	"strings"
)

// Port 描述宿主端口到容器端口的映射；Proto 为空表示 tcp。
type Port struct {
	Host      int    `json:"host"`
	Container int    `json:"container"`
	Proto     string `json:"proto"`
}

// Volume 描述命名数据卷，实际卷名为 gomon-<app>-<name>。
type Volume struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// App 是一个可安装的应用定义。
type App struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Category    string   `json:"category"`
	Description string   `json:"description"`
	Image       string   `json:"image"`
	Tag         string   `json:"tag"`
	Ports       []Port   `json:"ports"`
	Env         []string `json:"env"`
	Volumes     []Volume `json:"volumes"`
	Website     string   `json:"website,omitempty"`
	// CapAdd 申请额外的 Linux capabilities，仅目录内固定使用。
	CapAdd []string `json:"-"`
	// Devices 需要映射进容器的宿主机设备路径。
	Devices []string `json:"-"`
}

// Ref 返回带标签的完整镜像地址。
func (a App) Ref() string { return a.Image + ":" + a.Tag }

// ContainerName 返回安装后的容器名，固定前缀便于识别。
func (a App) ContainerName() string { return "gomon-" + a.ID }

// VolumeName 返回命名卷的完整名称。
func (a App) VolumeName(v Volume) string { return "gomon-" + a.ID + "-" + v.Name }

// Binds 返回 Docker 的 "卷名:容器路径" 绑定列表。
func (a App) Binds() []string {
	if len(a.Volumes) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.Volumes))
	for _, v := range a.Volumes {
		out = append(out, a.VolumeName(v)+":"+v.Path)
	}
	return out
}

// catalog 是内置应用清单，镜像标签固定，避免 latest 漂移。
var catalog = []App{
	{
		ID:          "nginx",
		Name:        "Nginx",
		Category:    "网站",
		Description: "轻量静态站点与反向代理，站点文件位于数据卷 gomon-nginx-html。",
		Image:       "nginx",
		Tag:         "1.27-alpine",
		Ports:       []Port{{Host: 8088, Container: 80}},
		Volumes:     []Volume{{Name: "html", Path: "/usr/share/nginx/html"}},
	},
	{
		ID:          "postgres",
		Name:        "PostgreSQL",
		Category:    "数据库",
		Description: "关系型数据库，默认用户 postgres、密码 gomon、库 gomon，请安装后修改密码。",
		Image:       "postgres",
		Tag:         "16-alpine",
		Ports:       []Port{{Host: 5432, Container: 5432}},
		Env:         []string{"POSTGRES_PASSWORD=gomon", "POSTGRES_DB=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/var/lib/postgresql/data"}},
	},
	{
		ID:          "mysql",
		Name:        "MySQL",
		Category:    "数据库",
		Description: "关系型数据库，root 默认密码 gomon，请安装后立即修改。",
		Image:       "mysql",
		Tag:         "8.4",
		Ports:       []Port{{Host: 3306, Container: 3306}},
		Env:         []string{"MYSQL_ROOT_PASSWORD=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/var/lib/mysql"}},
	},
	{
		ID:          "mariadb",
		Name:        "MariaDB",
		Category:    "数据库",
		Description: "MySQL 兼容的分支数据库，root 默认密码 gomon，端口 3307 以便与 MySQL 共存。",
		Image:       "mariadb",
		Tag:         "11",
		Ports:       []Port{{Host: 3307, Container: 3306}},
		Env:         []string{"MARIADB_ROOT_PASSWORD=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/var/lib/mysql"}},
	},
	{
		ID:          "mongodb",
		Name:        "MongoDB",
		Category:    "数据库",
		Description: "文档数据库，默认管理员 admin、密码 gomon，请安装后修改。",
		Image:       "mongo",
		Tag:         "7",
		Ports:       []Port{{Host: 27017, Container: 27017}},
		Env:         []string{"MONGO_INITDB_ROOT_USERNAME=admin", "MONGO_INITDB_ROOT_PASSWORD=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/data/db"}},
	},
	{
		ID:          "redis",
		Name:        "Redis",
		Category:    "缓存",
		Description: "内存键值数据库，开启 AOF 持久化，数据位于数据卷 gomon-redis-data。",
		Image:       "redis",
		Tag:         "7.4-alpine",
		Ports:       []Port{{Host: 6379, Container: 6379}},
		Volumes:     []Volume{{Name: "data", Path: "/data"}},
	},
	{
		ID:          "memcached",
		Name:        "Memcached",
		Category:    "缓存",
		Description: "高性能内存对象缓存，纯内存运行，重启后数据不保留。",
		Image:       "memcached",
		Tag:         "1.6-alpine",
		Ports:       []Port{{Host: 11211, Container: 11211}},
	},
	{
		ID:          "rabbitmq",
		Name:        "RabbitMQ",
		Category:    "消息队列",
		Description: "AMQP 消息队列，管理后台 15672 默认用户 gomon、密码 gomon。",
		Image:       "rabbitmq",
		Tag:         "3.13-management",
		Ports:       []Port{{Host: 5672, Container: 5672}, {Host: 15672, Container: 15672}},
		Env:         []string{"RABBITMQ_DEFAULT_USER=gomon", "RABBITMQ_DEFAULT_PASS=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/var/lib/rabbitmq"}},
	},
	{
		ID:          "meilisearch",
		Name:        "Meilisearch",
		Category:    "搜索",
		Description: "轻量全文搜索引擎，主密钥为 gomon-meili-key-2024，生产环境请修改。",
		Image:       "getmeili/meilisearch",
		Tag:         "v1.10",
		Ports:       []Port{{Host: 7700, Container: 7700}},
		Env:         []string{"MEILI_MASTER_KEY=gomon-meili-key-2024", "MEILI_ENV=production"},
		Volumes:     []Volume{{Name: "data", Path: "/meili_data"}},
	},
	{
		ID:          "uptime-kuma",
		Name:        "Uptime Kuma",
		Category:    "监控",
		Description: "自托管可用性监控面板，首次打开页面时创建管理员账号。",
		Image:       "louislam/uptime-kuma",
		Tag:         "1",
		Ports:       []Port{{Host: 3001, Container: 3001}},
		Volumes:     []Volume{{Name: "data", Path: "/app/data"}},
		Website:     "https://github.com/louislam/uptime-kuma",
	},
	{
		ID:          "grafana",
		Name:        "Grafana",
		Category:    "监控",
		Description: "指标可视化面板，默认用户 admin、密码 gomon，首次登录后请修改。",
		Image:       "grafana/grafana",
		Tag:         "11.3.0",
		Ports:       []Port{{Host: 3002, Container: 3000}},
		Env:         []string{"GF_SECURITY_ADMIN_PASSWORD=gomon"},
		Volumes:     []Volume{{Name: "data", Path: "/var/lib/grafana"}},
		Website:     "https://grafana.com/",
	},
	{
		ID:          "prometheus",
		Name:        "Prometheus",
		Category:    "监控",
		Description: "指标采集与时序数据库，默认抓取自身，可编辑数据卷中的 prometheus.yml 增加目标。",
		Image:       "prom/prometheus",
		Tag:         "v2.54.1",
		Ports:       []Port{{Host: 9090, Container: 9090}},
		Volumes:     []Volume{{Name: "data", Path: "/prometheus"}},
		Website:     "https://prometheus.io/",
	},
	{
		ID:          "gitea",
		Name:        "Gitea",
		Category:    "开发",
		Description: "自托管 Git 服务，首次打开页面完成安装（内置 SQLite），SSH 端口 2222。",
		Image:       "gitea/gitea",
		Tag:         "1.22",
		Ports:       []Port{{Host: 3003, Container: 3000}, {Host: 2222, Container: 22}},
		Volumes:     []Volume{{Name: "data", Path: "/data"}},
		Website:     "https://about.gitea.com/",
	},
	{
		ID:          "adminer",
		Name:        "Adminer",
		Category:    "工具",
		Description: "单文件数据库管理界面，登录时服务器填宿主机内网 IP（如 172.17.0.1）。",
		Image:       "adminer",
		Tag:         "4",
		Ports:       []Port{{Host: 8081, Container: 8080}},
		Website:     "https://www.adminer.org/",
	},
	{
		ID:          "vaultwarden",
		Name:        "Vaultwarden",
		Category:    "工具",
		Description: "兼容 Bitwarden 的轻量密码管理器，正式使用请配置 HTTPS 反向代理。",
		Image:       "vaultwarden/server",
		Tag:         "1.32.1",
		Ports:       []Port{{Host: 8087, Container: 80}},
		Volumes:     []Volume{{Name: "data", Path: "/data"}},
		Website:     "https://github.com/dani-garcia/vaultwarden",
	},
	{
		ID:          "syncthing",
		Name:        "Syncthing",
		Category:    "媒体",
		Description: "点对点文件同步，Web 管理端口 8384，同步端口 22000。",
		Image:       "syncthing/syncthing",
		Tag:         "1.27",
		Ports:       []Port{{Host: 8384, Container: 8384}, {Host: 22000, Container: 22000}},
		Volumes:     []Volume{{Name: "data", Path: "/var/syncthing"}},
		Website:     "https://syncthing.net/",
	},
	{
		ID:          "jellyfin",
		Name:        "Jellyfin",
		Category:    "媒体",
		Description: "开源媒体服务器，Web 端口 8096，媒体目录可挂载到数据卷 gomon-jellyfin-data。",
		Image:       "jellyfin/jellyfin",
		Tag:         "10.9",
		Ports:       []Port{{Host: 8096, Container: 8096}},
		Volumes:     []Volume{{Name: "data", Path: "/config"}, {Name: "cache", Path: "/cache"}},
		Website:     "https://jellyfin.org/",
	},
	{
		ID:          "openvpn",
		Name:        "OpenVPN Access Server",
		Category:    "网络",
		Description: "自托管 VPN 服务端，管理地址 https://<服务器IP>:943/admin，免费授权 2 个并发连接，需要宿主机加载 tun 模块。",
		Image:       "openvpn/openvpn-as",
		Tag:         "latest",
		Ports:       []Port{{Host: 943, Container: 943}, {Host: 1194, Container: 1194, Proto: "udp"}},
		Volumes:     []Volume{{Name: "data", Path: "/openvpn"}},
		CapAdd:      []string{"NET_ADMIN"},
		Devices:     []string{"/dev/net/tun"},
		Website:     "https://openvpn.net/access-server/",
	},
}

// All 返回全部内置应用。
func All() []App {
	out := make([]App, len(catalog))
	copy(out, catalog)
	return out
}

// Find 按 ID 查找应用。
func Find(id string) (App, bool) {
	for _, a := range catalog {
		if a.ID == id {
			return a, true
		}
	}
	return App{}, false
}

// idPattern 与 Docker 容器名规则一致，目录中的 ID 需可直接拼进容器名。
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// capPattern 限定 capability 形式，避免拼入非法字符。
var capPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,31}$`)

// validate 校验目录自洽性，供测试与后续加载外部目录时复用。
func validate(list []App) error {
	seen := map[string]bool{}
	for _, a := range list {
		if !idPattern.MatchString(a.ID) {
			return fmt.Errorf("应用 %q 的 ID 不合法", a.ID)
		}
		if seen[a.ID] {
			return fmt.Errorf("应用 ID 重复: %s", a.ID)
		}
		seen[a.ID] = true
		if a.Name == "" || a.Category == "" || a.Description == "" {
			return fmt.Errorf("应用 %s 缺少名称/分类/描述", a.ID)
		}
		if a.Image == "" || a.Tag == "" || strings.ContainsAny(a.Image, ":@ ") {
			return fmt.Errorf("应用 %s 的镜像或标签不合法", a.ID)
		}
		for _, p := range a.Ports {
			if p.Host < 1 || p.Host > 65535 || p.Container < 1 || p.Container > 65535 {
				return fmt.Errorf("应用 %s 的端口超出范围", a.ID)
			}
			switch p.Proto {
			case "", "tcp", "udp":
			default:
				return fmt.Errorf("应用 %s 的端口协议不合法: %s", a.ID, p.Proto)
			}
		}
		for _, e := range a.Env {
			if !strings.Contains(e, "=") || strings.HasPrefix(e, "=") {
				return fmt.Errorf("应用 %s 的环境变量不合法: %s", a.ID, e)
			}
		}
		for _, v := range a.Volumes {
			if v.Name == "" || !strings.HasPrefix(v.Path, "/") {
				return fmt.Errorf("应用 %s 的数据卷不合法", a.ID)
			}
		}
		for _, c := range a.CapAdd {
			if !capPattern.MatchString(c) {
				return fmt.Errorf("应用 %s 的 capability 不合法: %s", a.ID, c)
			}
		}
		for _, d := range a.Devices {
			if !strings.HasPrefix(d, "/dev/") || strings.Contains(d, "..") {
				return fmt.Errorf("应用 %s 的设备路径不合法: %s", a.ID, d)
			}
		}
	}
	return nil
}
