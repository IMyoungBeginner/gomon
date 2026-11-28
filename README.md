# gomon · 轻量 Linux 服务器监控面板

面向个人云服务器的单机监控面板：Go 单二进制 + 内嵌前端，无数据库、无第三方依赖、无外部请求。
常驻内存约 12–16MB，空闲 CPU < 1%。

## 功能

| 模块 | 指标 |
|---|---|
| CPU | 总使用率、逐核使用率、5 分钟曲线 |
| 内存 | 已用/可用/缓存、Swap、使用率曲线 |
| 磁盘 | 自动发现真实块设备，容量/可用/占用率、inode 使用率、读写速率/IOPS/繁忙度 |
| 网络 | 各网卡接收/发送速率、累计流量、错误与丢包 |
| 负载 | 1/5/15 分钟负载、运行线程数 |
| 系统 | 运行时长、主机名、发行版、内核 |
| 进程 | 按 CPU / 内存排序，用户、RSS、线程数、完整命令行；点击行查看 FD、IO、cgroup、启动时间等详情 |
| Docker | 容器列表、按 Compose 项目分组与项目级启停、容器启停/重启、末尾 200 行日志、懒加载 CPU/内存/网络统计（直连 unix socket，无 SDK） |
| 应用 | 内置 Docker 应用商店（18 个常用服务：Nginx、Redis、MySQL、PostgreSQL、MongoDB、Grafana、Gitea、Jellyfin、OpenVPN 等），一键安装、启停与卸载，安装进度可见（卸载保留数据卷） |
| 网络页 | 公网 IP、NAT 类型、网卡（地址/状态/速率上限/峰值/利用率）、IPv4+IPv6 路由、DNS、ARP、监听端口、TCP 状态、socket 与 conntrack |
| 趋势 | 最近 1 小时 CPU/内存/负载/网络曲线，1/5/15/60 分钟切换 |
| 告警 | 配置化阈值规则、持续时长与冷却、最近事件、webhook（generic/feishu）通知 |
| 拨测 | HTTP/TCP 可用性、响应延迟、TLS 证书剩余天数，可接入告警 |
| 日志 | 白名单文件的尾随查看、关键字过滤、增量推送 |
| 服务 | 配置的 systemd 单元状态、内存、重启次数 |
| 导出 | Prometheus `/metrics` 文本与表格 CSV 下载 |

## 架构

```
┌──────────────────────────── 单个 Go 进程 ────────────────────────────┐
│  采集 goroutine                           HTTP 层                     │
│  ├─ 5s   /proc/stat, meminfo,            net/http + ServeMux          │
│  │        net/dev, loadavg, uptime        ├─ 安全头 / CSP              │
│  ├─ 10s  进程扫描（差值算 CPU%）          ├─ 会话登录/Basic + 失败限流  │
│  ├─ 15s  磁盘（Statfs + diskstats）       └─ 只读原子快照，不阻塞采集   │
│  └─ 15s  systemd 服务状态（可配置）                                   │
│                                                                       │
│  独立协程：拨测（http/tcp，可配置间隔）                                │
│  内存环形缓冲：最近 1 小时趋势点                                       │
│                    │                                                  │
│                    └── atomic.Value 快照 ──> JSON / WS / metrics       │
│                                                                       │
│  go:embed：页面 / 脚本 / 样式（共 20 个文件）                        │
└───────────────────────────────────────────────────────────────────────┘
```

设计要点：

- **单写多读**：所有采样在同一 goroutine 内完成，结果整体写入 `atomic.Value`，HTTP 与 WebSocket 只做无锁读取，互不阻塞。
- **分层解耦**：`server` 只依赖 `Source` 接口，`collect` 只依赖 `model`，便于用假数据测试。
- **分级采样**：基础指标 5s、进程 10s、磁盘 15s，把开销大的采集降频。
- **前端零依赖**：Canvas 自绘折线，不引用任何 CDN，符合“不采集任何外部数据”。

## 目录结构

```
gomon/
├── cmd/gomon/main.go            # 装配与启动
├── internal/
│   ├── config/config.go         # 配置合并、校验、密码哈希
│   ├── model/model.go           # JSON 契约
│   ├── collect/                 # 采集器（cpu/mem/disk/net/proc/服务/进程详情）
│   ├── alert/                   # 告警规则评估与 webhook 通知
│   ├── probe/                   # http/tcp 拨测
│   ├── docker/                  # Docker Engine API 客户端（unix socket）
│   ├── apps/                    # 内置应用目录（镜像、端口、环境变量、数据卷）
│   └── server/                  # 路由、中间件、认证、限流、日志与导出
├── web/                         # 内嵌前端（embed.go + 20 个静态文件）
├── install.sh                   # 一键安装/卸载
├── gomon.service                # systemd 单元模板
├── Makefile
└── README.md
```

## 采集实现

| 指标 | 来源 | 算法 |
|---|---|---|
| CPU | `/proc/stat` | `100 × (1 − Δidle+Δiowait⁄Δtotal)`，7 列 jiffies 累加 |
| 内存 | `/proc/meminfo` | `used = MemTotal − MemAvailable`（旧内核退化为 Free+Buffers+Cached） |
| 磁盘 | `/proc/self/mounts` + `statfs` | 仅 `/dev/` 设备 + 真实文件系统白名单；用 `fsid` 去重 bind mount，同设备取最短挂载点 |
| 磁盘 I/O | `/proc/diskstats` | 分区回退到整盘；速率 = Δsectors×512/Δt，繁忙度 = Δio_ms/Δt |
| 网络 | `/proc/net/dev` | 排除 `lo`，速率 = Δbytes / Δt，同时保留错误与丢包计数 |
| 服务 | `systemctl show` | 每 15 秒读取配置单元的 ActiveState/内存/重启次数 |
| 拨测 | HTTP/TCP 客户端 | 并发探测，记录状态码、延迟、TLS 证书剩余天数 |
| 告警 | 内存评估 | 条件持续 `for` 秒后触发，`cooldown` 秒内不重复通知 |
| 负载/线程 | `/proc/loadavg` | 直接读取，第四列 `runnable/threads` |
| 运行时长 | `/proc/uptime` | 首字段 |
| 进程 | `/proc/<pid>/stat` `cmdline` | CPU% = `(Δutime+Δstime) / 100 / Δt × 100`；RSS = 页数 × 页大小 |

## 构建

需要 Go 1.21+（仅构建时需要，运行不需要）：

```bash
make build          # 生成 ./gomon（约 7MB，静态链接）
make test           # 单元测试
make build-all      # 交叉编译 amd64 / arm64 / armv7
./gomon --once      # 打印一份采样 JSON，便于核对
```

## 部署

### 方式一：一键安装（推荐）

```bash
sudo bash install.sh
```

脚本会：定位二进制 → 检测端口占用 → 创建 `gomon` 系统用户 → 生成随机密码 →
写入 `/etc/gomon/config.json`（0600）→ 安装 systemd 服务 → `enable --now` → 打印访问地址与密码。

非交互用法：

```bash
sudo GOMON_PORT=9000 GOMON_PASSWORD='your-password' bash install.sh
```

卸载：`sudo bash install.sh --uninstall`，会停止并禁用服务、删除 systemd 单元、`/opt/gomon`、`/etc/gomon`、
非 systemd 安装产生的 `/var/log/gomon.log`，以及 `gomon` 系统用户与用户组。

### 方式二：手动 systemd

```bash
sudo make build
sudo install -d /opt/gomon /etc/gomon
sudo install -m 0755 gomon /opt/gomon/gomon
sudo useradd --system --no-create-home --shell /usr/sbin/nologin gomon
# 写 /etc/gomon/config.json（参考下方配置项），chown gomon 并 chmod 600
sudo cp gomon.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now gomon
```

### 方式三：无 systemd（容器、OpenWrt、旧系统）

```bash
nohup /opt/gomon/gomon --host 0.0.0.0 --port 8080 --password 'xxx' >/var/log/gomon.log 2>&1 &
```

## 配置

优先级：命令行 > 环境变量（`GOMON_*`）> 配置文件 > 默认值。

| 键 | 默认 | 说明 |
|---|---|---|
| `host` | `127.0.0.1` | 监听地址；设为 `0.0.0.0` 允许远程访问 |
| `port` | `8080` | 监听端口 |
| `user` | `admin` | 登录用户名 |
| `salt` / `password_hash` | — | `sha256(salt+password)`，由脚本生成 |
| `interval` | `5` | 基础指标采样间隔（秒，2–60） |
| `proc_interval` | `10` | 进程采样间隔（秒） |
| `disk_interval` | `15` | 磁盘采样间隔（秒） |
| `proc_limit` | `30` | 进程列表默认条数（上限 100） |
| `trust_proxy` | `false` | 反代后开启，才采信 `X-Forwarded-For` |
| `docker_socket` | `/var/run/docker.sock` | Docker Engine unix socket 路径 |
| `disk.exclude` | `[]` | 挂载点排除正则，如 `["^/var/lib/docker"]` |
| `services` | `[]` | 要监控的 systemd 单元，如 `["nginx.service","ssh.service"]` |
| `alerts.rules` | 三条默认规则 | 告警规则，见下方示例；设为 `[]` 可关闭全部规则 |
| `alerts.webhook.url` / `.type` | 空 / `generic` | 告警通知地址，类型 `generic` 或 `feishu` |
| `alerts.history` | `200` | 最近事件保留条数（上限 2000） |
| `probes.interval` | `30` | 拨测轮询间隔（秒，10–3600） |
| `probes.targets` | `[]` | 拨测目标，见下方示例 |
| `logs.files` | 自动探测 | 日志白名单，每项含 `name` 与绝对路径 `path`；未配置时自动收录存在的 `/var/log/{syslog,messages,kern.log,auth.log,secure}`，显式设为 `[]` 可关闭 |
| `logs.lines` | `200` | 日志页默认显示行数（20–2000） |
| `net.exclude` | `["^lo$"]` | 网卡排除正则，匹配项不计入聚合速率 |
| `net.stun_servers` | 3 个公共 STUN | NAT 类型探测服务器（`host:port`），设为 `[]` 可关闭外部探测 |
| `session_ttl` | `720` | 登录会话有效期（分钟，5–43200），重启后会话失效 |
| `allow_destructive` | `false` | 危险操作总开关（删除容器/镜像等），关闭时相关接口返回 403 |

告警与拨测配置示例：

```json
{
  "services": ["nginx.service", "ssh.service"],
  "alerts": {
    "rules": [
      {"name": "CPU 使用率", "metric": "cpu", "op": ">", "threshold": 90, "for": 60, "cooldown": 600, "severity": "warning"},
      {"name": "根分区", "metric": "disk", "mount": "/", "op": ">", "threshold": 85, "for": 60, "cooldown": 1800, "severity": "critical"},
      {"name": "站点拨测", "metric": "probe", "probe": "example", "op": ">", "threshold": 0.5, "for": 30, "cooldown": 300, "severity": "critical"}
    ],
    "webhook": {"url": "https://open.feishu.cn/open-apis/bot/v2/hook/xxx", "type": "feishu"}
  },
  "probes": {
    "interval": 30,
    "targets": [
      {"name": "example", "type": "http", "target": "https://example.com", "timeout": 5},
      {"name": "mysql", "type": "tcp", "target": "127.0.0.1:3306", "timeout": 3}
    ]
  },
  "logs": {
    "files": [
      {"name": "syslog", "path": "/var/log/syslog"},
      {"name": "nginx-error", "path": "/var/log/nginx/error.log"}
    ]
  }
}
```

`metric` 支持 `cpu`/`mem`/`disk`/`load`/`probe`，`op` 支持 `>`/`>=`/`<`/`<=`；
`probe` 规则以拨测失败计 1、成功计 0，因此阈值为 0.5 时表示“失败即告警”。

命令行参数与配置键一一对应（`--interval`、`--proc-interval` 等），另有：

```bash
./gomon --password 'xxx'   # 临时设置密码（不写文件）
./gomon --docker-socket /run/docker.sock   # 指定 Docker socket
./gomon --services nginx.service,ssh.service   # 临时指定服务列表
./gomon --session-ttl 720  # 会话有效期（分钟）
./gomon --allow-destructive # 允许删除容器/镜像等危险操作
./gomon --insecure         # 允许无密码监听非回环地址（不推荐）
./gomon --once             # 打印一次采样后退出
./gomon --version
```

## API

| 路径 | 说明 |
|---|---|
| `GET /` | 监控页面 |
| `GET /docker` | Docker 容器管理页面 |
| `GET /apps` | 应用商店页面 |
| `GET /network` | 端口与连接页面 |
| `GET /trend` | 历史趋势页面 |
| `GET /alerts` | 告警中心页面 |
| `GET /probes` | 拨测页面 |
| `GET /logs` | 日志查看页面 |
| `GET /login` / `POST /login` | 登录页与会话登录（同源表单） |
| `POST /logout` | 退出登录并清除会话 |
| `GET /api/meta` | 认证、危险操作开关、Docker（含项目启停）与趋势能力探测 |
| `GET /api/net` | 网络快照：公网 IP、NAT 类型、网卡、路由、DNS、ARP、监听端口、TCP 状态、socket 与 conntrack |
| `GET /api/stat` | 基础指标快照 |
| `GET /api/procs?sort=cpu&limit=30` | 进程列表，`sort ∈ cpu/mem/pid/name` |
| `GET /api/proc?pid=123` | 单个进程详情（FD、IO、cgroup、启动时间等） |
| `GET /api/services` | 配置的 systemd 服务状态 |
| `GET /api/history?minutes=60` | 最近 1 小时趋势点 |
| `GET /api/alerts` | 告警规则状态与最近事件 |
| `GET /api/probes` | 拨测结果 |
| `GET /api/logs` | 日志白名单；带 `name` 与 `offset` 时返回增量内容 |
| `GET /api/export?type=disks\|procs\|listeners\|trend` | CSV 导出 |
| `GET /metrics` | Prometheus 文本格式指标 |
| `GET /api/docker/containers` | 容器列表（含已停止） |
| `GET /api/docker/containers/{id}/logs?tail=200` | 末尾日志，`tail` 上限 2000，单次最多 64KB |
| `GET /api/docker/containers/{id}/stats` | CPU / 内存 / 网络 / 进程数快照 |
| `POST /api/docker/containers/{id}/start\|stop\|restart` | 启停/重启，需 `X-Requested-With: gomon` |
| `POST /api/docker/projects/{project}/start\|stop\|restart` | 对 Compose 项目下全部容器执行操作，需 `X-Requested-With: gomon` |
| `GET /api/apps` | 内置应用目录 + 本机安装状态 + 安装进度 |
| `POST /api/apps/{id}/start\|stop` | 启动/停止已安装应用，需 `X-Requested-With: gomon` |
| `POST /api/apps/{id}/install` | 拉取镜像并创建、启动容器，需 `allow_destructive`，异步执行 |
| `POST /api/apps/{id}/uninstall` | 删除容器并保留数据卷，需 `allow_destructive` |
| `GET /ws?channels=stat,procs,docker,net,services,alerts,probes,logs` | WebSocket 实时订阅，连接后立即推送首帧；`logs` 需客户端发送 `{type:"logs",name,offset}` |
| `GET /healthz` | 探活，免鉴权，返回 `ok` / 503 |

```json
{
  "ts": 1764140000, "interval": 5,
  "host": {"name":"srv","os":"Debian 12","kernel":"6.1.0","cores":4},
  "cpu": {"pct": 12.4, "cores": [8.1, 22.0, 5.5, 14.0]},
  "mem": {"total": 8388608000, "used": 2147483648, "pct": 25.6, "swap_total": 0},
  "disks": [{"mount":"/","fstype":"ext4","total":107374182400,"used":42949672960,"pct":40.0}],
  "net": {"rx_rate": 10240, "tx_rate": 4096, "rx_total": 12345678, "tx_total": 8765432},
  "load": [0.52, 0.61, 0.48], "tasks": {"running": 2, "total": 234},
  "uptime": 864000
}
```

前端通过 `/ws` 接收实时推送：基础指标和进程列表由采集事件触发，连接建立时立即发送首帧。WebSocket 断开会自动重连，重连期间降级为原 HTTP 轮询；页面切到后台时暂停连接，回到前台立即重连。

## 端口与连接

访问 `/network`（顶栏「网络」）：

- 监听端口来自 `/proc/net/{tcp,tcp6,udp,udp6}`：TCP 状态 `0A` 与未连接 UDP 视为监听。
- 展示协议、地址、端口、进程（PID）、用户与范围；绑定非回环、非组播地址标记为「对外」。
- TCP 连接按 ESTABLISHED / LISTEN / TIME_WAIT / CLOSE_WAIT 等状态统计。
- 公网 IP 只统计网卡上直接配置的全局单播地址，排除私网、回环、链路本地、CGNAT 与保留网段；NAT 后的出口 IP 无法从本机获知。
- NAT 类型通过多个 STUN 服务器从同一本地端口观察出口映射：无 NAT / 锥形（NAT1-3）/ 对称 NAT（NAT4）。该探测会产生外部 UDP 请求，可用 `net.stun_servers: []` 关闭；锥形 NAT 无法进一步区分全锥/受限/端口受限。
- 进程名通过 socket inode 反查 `/proc/<pid>/fd`，权限不足时显示「未知」；未命中的 inode 做 30 秒负缓存，避免重复扫描。

该页面只读，不修改防火墙规则。`nft`/`iptables` 读取需要 root，因此用端口暴露面辅助判断外部可达性。

## Docker 页面

访问 `/docker`（顶栏「Docker」）即可管理本机容器：

- 容器列表通过 WebSocket 每 2 秒推送，支持按名称/镜像过滤与「仅显示运行中」。
- 按 Docker Compose 标签（`com.docker.compose.project` / `service`）分组，项目标题可一键启动/停止/重启整个项目。
  该能力只操作已存在的容器，不解析 compose 文件、不创建网络/卷，也不执行 `up/down`。
- 启动 / 停止 / 重启容器（不提供删除容器与镜像管理）。
- 展开「详情」时懒加载该容器的 CPU、内存、网络、进程数，并拉取末尾 200 行日志（最多 64KB），日志支持手动刷新。

实现上使用标准库直连 Docker Engine API over unix socket，首次请求协商接口版本，无第三方 SDK。
运行用户需要具备 `docker` 组权限（等价于 root）：`install.sh` 检测到 socket 时会自动 `usermod -aG docker gomon`，
Docker 页面不可用时请先确认 socket 路径与权限。

## 应用商店

访问 `/apps`（顶栏「应用」）按分类浏览内置应用，一键安装常用服务：

| 应用 | 分类 | 镜像 | 端口 | 数据卷 |
|---|---|---|---|---|
| Nginx | 网站 | `nginx:1.27-alpine` | 8088 → 80 | `gomon-nginx-html` |
| PostgreSQL | 数据库 | `postgres:16-alpine` | 5432 → 5432 | `gomon-postgres-data` |
| MySQL | 数据库 | `mysql:8.4` | 3306 → 3306 | `gomon-mysql-data` |
| MariaDB | 数据库 | `mariadb:11` | 3307 → 3306 | `gomon-mariadb-data` |
| MongoDB | 数据库 | `mongo:7` | 27017 → 27017 | `gomon-mongodb-data` |
| Redis | 缓存 | `redis:7.4-alpine` | 6379 → 6379 | `gomon-redis-data` |
| Memcached | 缓存 | `memcached:1.6-alpine` | 11211 → 11211 | — |
| RabbitMQ | 消息队列 | `rabbitmq:3.13-management` | 5672、15672 | `gomon-rabbitmq-data` |
| Meilisearch | 搜索 | `getmeili/meilisearch:v1.10` | 7700 → 7700 | `gomon-meilisearch-data` |
| Uptime Kuma | 监控 | `louislam/uptime-kuma:1` | 3001 → 3001 | `gomon-uptime-kuma-data` |
| Grafana | 监控 | `grafana/grafana:11.3.0` | 3002 → 3000 | `gomon-grafana-data` |
| Prometheus | 监控 | `prom/prometheus:v2.54.1` | 9090 → 9090 | `gomon-prometheus-data` |
| Gitea | 开发 | `gitea/gitea:1.22` | 3003 → 3000、2222 → 22 | `gomon-gitea-data` |
| Adminer | 工具 | `adminer:4` | 8081 → 8080 | — |
| Vaultwarden | 工具 | `vaultwarden/server:1.32.1` | 8087 → 80 | `gomon-vaultwarden-data` |
| Syncthing | 媒体 | `syncthing/syncthing:1.27` | 8384、22000 | `gomon-syncthing-data` |
| Jellyfin | 媒体 | `jellyfin/jellyfin:10.9` | 8096 → 8096 | `gomon-jellyfin-data`、`gomon-jellyfin-cache` |
| OpenVPN Access Server | 网络 | `openvpn/openvpn-as:latest` | 943、1194/udp | `gomon-openvpn-data` |

- 目录内置于代码：镜像、标签、端口、环境变量全部固定，不接受页面输入，也不会执行任意命令。
- 安装由后台任务完成（拉取镜像 → 创建容器 → 启动），页面轮询展示进度；容器名固定为 `gomon-<id>`，
  并带 `gomon.app=<id>` 标签，重启策略为 `unless-stopped`。
- 启动/停止不受限制；**安装与卸载属于危险操作**，需要 `--allow-destructive`（或配置 `allow_destructive=true`），
  否则接口返回 403。
- 卸载只删除容器并保留命名数据卷，重新安装可继续使用原数据；需要彻底清理时手动 `docker volume rm`。
- OpenVPN Access Server 需要 `NET_ADMIN` 能力与宿主机 `/dev/net/tun`（内核 tun 模块），由目录固定申请；
  免费授权为 2 个并发连接，安装后访问 `https://<服务器IP>:943/admin` 完成初始化。
- 应用端口会监听全部网卡，公网机器请配合防火墙限制访问范围；PostgreSQL/MySQL 默认密码为 `gomon`，安装后请立即修改。

## 趋势与告警

- `/trend` 由服务端内存环形缓冲提供最近 1 小时数据，按采样间隔存储（默认 5s 约 720 点），
  页面可切换 1/5/15/60 分钟，支持导出对应区间的 CSV。
- `/alerts` 展示每条规则的当前值、触发状态与持续时间，以及最近事件。
- 规则只在配置文件中定义，页面只读；条件持续 `for` 秒后才触发，`cooldown` 控制重复通知间隔。
- 配置 webhook 后，触发与恢复都会 POST：`generic` 发送结构化 JSON，`feishu` 发送文本消息卡片格式。
  通知异步发送，超时 5 秒，失败只写日志，不影响采集。

## 拨测与日志

- `/probes` 对配置的 HTTP/TCP 目标并发探测，展示延迟、状态码、TLS 证书剩余天数与失败原因；
  失败状态可通过 `metric=probe` 的告警规则推送通知。
- `/logs` 只能读取 `logs.files` 白名单中的文件：首次打开回看末尾 64KB，之后按字节偏移增量推送
  （单次最多 128KB），支持关键字过滤、自动换行与自动刷新；文件轮转（变小）时自动从末尾重新读取。
- 未配置 `logs.files` 时，启动会自动探测系统日志：Debian/Ubuntu 取 `syslog`、`kern.log`、`auth.log`，
  RHEL 系取 `messages`、`secure`；只收录实际存在的文件，显式写 `[]` 则完全关闭。
  普通服务用户读取 `auth.log`/`secure` 通常需要加入 `adm` 组。

## 服务与导出

- 配置 `services` 后，概览页会出现服务卡片，显示 ActiveState、内存与重启次数；未配置时整块隐藏。
- `/metrics` 输出 Prometheus 文本指标（CPU、内存、磁盘、网卡、服务、拨测、告警数），可被 Prometheus 直接抓取。
- 概览磁盘/进程、网络监听端口、趋势页均提供 CSV 下载，文件带 UTF-8 BOM，Excel 可直接打开。

## 安全

- **认证**：浏览器使用登录页与会话 Cookie（`HttpOnly`、`SameSite=Strict`，有效期 `session_ttl`），API 客户端仍可使用 HTTP Basic Auth；密码以 `sha256(salt+password)` 存储，使用常量时间比较。会话只存内存，重启后需重新登录。
- **CSRF**：登录/登出校验 `Origin/Referer` 同源；Docker 等写操作额外要求 `X-Requested-With: gomon`。
- **默认不暴露**：默认仅监听 `127.0.0.1`；若监听非回环地址且未设置密码，程序**拒绝启动**。
- **暴力破解防护**：登录失败按 IP 统计，单 IP 60 秒内失败 10 次后返回 `429`（含 `Retry-After`）。
- **危险操作**：删除容器/镜像、安装与卸载应用等接口默认关闭，必须显式配置 `allow_destructive=true`。
- **响应头**：`Content-Security-Policy`（无 inline、无外域）、`X-Content-Type-Options`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`，不返回 `Server` 头。
- **接口收敛**：除登录/登出与 Docker、应用的写操作外仅允许 `GET/HEAD`，不读取请求体，请求头上限 8KB，各阶段超时齐全。
- **WebSocket**：复用会话 Cookie 或 Basic Auth，校验 Origin 同源、客户端帧掩码与 16KB 消息上限，30 秒心跳、75 秒读超时；仅订阅白名单内的数据频道。
- **Docker 操作**：仅 `/api/docker/` 与 `/api/apps/` 的写操作允许 `POST`，要求 `X-Requested-With: gomon` 且 Origin/Referer 同源（防 CSRF），容器 ID 与容器名白名单校验；日志与名称在前端一律以纯文本渲染。
- **应用安装**：只按内置目录创建容器，镜像/端口/环境变量均来自代码，页面无法传入自定义命令或挂载宿主机路径；卸载默认保留数据卷。个别目录（OpenVPN）会固定申请 `NET_ADMIN` 并映射 `/dev/net/tun`，不接受页面输入。
- **进程加固**：systemd 单元启用 `NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome=read-only`、`PrivateTmp`、`RestrictAddressFamilies`、`MemoryMax=64M` 等。
- **文件读取收敛**：日志页只按名称匹配 `logs.files` 白名单，接口不接受任意路径；导出与指标同样为只读。
- **外部请求**：仅告警 webhook 与拨测目标会发起出站请求，全部来自配置文件，不接受页面输入。

公网访问请务必加 TLS 反代（程序本身不处理 TLS）：

```nginx
server {
    listen 443 ssl http2;
    server_name monitor.example.com;
    ssl_certificate     /etc/letsencrypt/live/monitor.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/monitor.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 90s;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

反代后请在配置中将 `trust_proxy` 设为 `true`，否则限流取到的是反代 IP。

## 资源占用（实测）

| 项 | 数值 |
|---|---|
| 二进制 | 6.8 MB（静态，无依赖） |
| 常驻内存 RSS | 12–16 MB |
| 空闲 CPU | < 1% |
| 启动耗时 | < 100 ms |

## 兼容性

- 需要 Linux 内核 3.10+（读取 `/proc`），无 glibc 依赖（`CGO_ENABLED=0`）。
- 已验证：Debian 10+、Ubuntu 18.04+、CentOS 7+、Rocky/AlmaLinux 8+。
- CentOS 7 已 EOL，仍可运行但不建议继续使用。
- 容器内运行时 `/proc` 可能来自宿主，指标以容器视角为准。

## 验收清单

- [x] `./gomon --once` 输出完整 JSON
- [x] 未登录访问页面跳转登录页，接口返回 401；`/healthz` 免鉴权
- [x] 登录后写入会话 Cookie，登出后会话失效；Basic Auth 仍可用于 API
- [x] 连续 10 次错误密码后返回 429
- [x] 非回环 + 无密码拒绝启动
- [x] 响应头包含 CSP / nosniff / 无 Server 头
- [x] Docker 页面可列出容器、启停、查看日志与统计
- [x] 应用商店可安装应用并展示进度，卸载后容器删除、数据卷保留
- [x] 趋势页四张曲线图与时间范围切换正常
- [x] 告警规则触发/恢复会写入事件，配置 webhook 时收到通知
- [x] 拨测页展示延迟、状态码与证书剩余天数
- [x] 日志页仅能读取白名单文件，增量内容连续无重复
- [x] `/metrics` 可被 Prometheus 解析，CSV 导出内容完整
- [x] 常驻 RSS < 50MB
- [x] PC 与移动端自适应布局

## 常见问题

**端口被占用**：程序不会静默换端口，会直接报错。用 `--port` 或 `GOMON_PORT` 指定其他端口；安装脚本会在安装前检测。

**磁盘列表为空**：只统计 `/dev/` 下的真实块设备。若根分区是 `overlay`（容器）或 `tmpfs`，属于预期行为。

**Swap 占用很高但内存充足**：这是 Linux 的正常策略，面板如实展示，不影响判定。

**想改密码**：重新执行 `install.sh`（会覆盖配置），或修改 `/etc/gomon/config.json` 中的 `salt` / `password_hash` 后 `systemctl restart gomon`。

**忘记密码**：执行 `sudo bash install.sh` 重新安装即可生成新密码。
