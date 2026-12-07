# gomon · 轻量 Linux 服务器监控面板

面向个人云服务器的单机监控面板：Go 单二进制 + 内嵌前端，无数据库、无第三方依赖、无外部请求。
常驻内存约 12–16MB，空闲 CPU < 1%。

> 作品展示页（含界面实拍截图）：https://imyoungbeginner.github.io/gomon-site/
> 课程大作业的运行与制作说明见 [`制作说明.md`](制作说明.md)。

## 功能

| 模块 | 指标 |
|---|---|
| CPU | 总使用率、逐核使用率、5 分钟曲线 |
| 内存 | 已用/可用/缓存、Swap、使用率曲线 |
| 磁盘 | 自动发现真实块设备，容量/可用/占用率、inode 使用率、读写速率/IOPS/繁忙度 |
| 网络 | 各网卡接收/发送速率、累计流量、错误与丢包 |
| 负载 | 1/5/15 分钟负载、运行线程数 |
| 系统 | 运行时长、主机名、发行版、内核 |
| 健康 | 0-100 健康分与异常项诊断；`gomon --diagnose` 可在故障机器上离线体检 |
| 进程 | 按 CPU / 内存 / 卡死优先排序，用户、RSS、线程数、内核等待点、状态持续时长、完整命令行；点击行查看 FD、IO、cgroup、启动时间等详情；开启 `proc.allow_kill` 后可终止进程 |
| Docker | 容器列表、按 Compose 项目分组与项目级启停、容器启停/重启、末尾 200 行日志、懒加载 CPU/内存/网络统计（直连 unix socket，无 SDK）；开启 `allow_destructive` 后可粘贴 compose 内容或指定主机 compose 文件部署项目，并下线项目（移除容器与网络，保留数据卷） |
| EasyTier | 组网状态：本机节点信息（网络名、虚拟 IP、NAT 类型、公网地址、监听协议）、组网对端列表、路由表、累计流量；支持增删连接器（connector）；页面内可查看安装状态并一键安装 / 卸载；开启 `--easytier-expose` 后面板只监听虚拟 IP，不经公网暴露 |
| 文件 | 配置根目录内的目录浏览、下载、上传、新建目录与删除；浏览与下载只读，写操作需 `allow_destructive`，路径严格限制在根目录内 |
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
│  go:embed：页面 / 脚本 / 样式（共 23 个文件）                        │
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
│   ├── health/                  # 健康评分引擎与文本报告（体检 CLI 与 /api/health 共用）
│   ├── alert/                   # 告警规则评估与 webhook 通知
│   ├── probe/                   # http/tcp 拨测
│   ├── docker/                  # Docker Engine API 客户端（unix socket）
│   ├── easytier/                # EasyTier 组网监控（调用 easytier-cli 解析 JSON）与官方脚本安装/卸载
│   └── server/                  # 路由、中间件、认证、限流、日志与导出
├── web/                         # 内嵌前端（embed.go + 23 个静态文件）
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
./gomon --diagnose  # 离线体检：健康分、异常项、建议与 Top 进程
./gomon --diagnose --json   # 体检 JSON，便于脚本消费
```

### 应急体检

无需安装、无需配置，把 `gomon` 拷到故障机器直接运行即可：

```bash
./gomon --diagnose         # 文本报告
./gomon --diagnose --json  # JSON 报告
```

评分依据 CPU、内存/Swap、磁盘与 inode、IO 繁忙度、负载、网卡错误增量、配置的 systemd 服务；
首次采样没有基线时只提示、不扣分。退出码：`2` 严重、`1` 警告、`0` 健康或仅提示，可直接用于脚本判断。

## 部署

### 方式一：一键安装（推荐）

```bash
sudo bash install.sh
```

脚本会依次询问：监听地址、端口、登录用户名、登录密码、Docker Socket、是否开启危险操作、
文件管理根目录与上传上限；随后定位二进制 → 检测端口占用 → 创建 `gomon` 系统用户 →
写入 `/etc/gomon/config.json`（0600）→ 安装 systemd 服务 → `enable --now` → 打印访问地址与密码。
直接回车即采用方括号内的默认值。

EasyTier 组网监控不做交互提问，如需指定路径或 RPC 地址，用 `GOMON_EASYTIER_CLI` /
`GOMON_EASYTIER_RPC` 环境变量传入（留空时 CLI 从 `PATH` 查找、RPC 用默认 `127.0.0.1:15888`）。

非交互用法（stdin 不是终端时自动跳过提问，可配合环境变量）：

```bash
sudo GOMON_PORT=9000 GOMON_PASSWORD='your-password' bash install.sh
sudo GOMON_PORT=9000 GOMON_FILES_ROOT=/srv/files GOMON_ALLOW_DESTRUCTIVE=1 bash install.sh < /dev/null
```

可用环境变量：`GOMON_BIND`、`GOMON_PORT`、`GOMON_USER`、`GOMON_PASSWORD`、`GOMON_DOCKER_SOCKET`、
`GOMON_ALLOW_DESTRUCTIVE`、`GOMON_FILES_ROOT`、`GOMON_FILES_MAX_UPLOAD_MB`、`GOMON_BIN`、
`GOMON_EASYTIER_CLI`、`GOMON_EASYTIER_RPC`；
完整说明可执行 `sudo bash install.sh --help`。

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
| `allow_destructive` | `false` | 危险操作总开关（文件上传/删除等），关闭时相关接口返回 403 |
| `proc.allow_kill` | `false` | 是否允许通过面板终止进程；开启后进程表出现「终止」按钮，PID 1 与面板自身进程受保护 |
| `files.root` | 空 | 文件管理根目录，留空关闭文件管理；启动时会解析为绝对路径并校验必须是已存在目录 |
| `files.max_upload_mb` | `1024` | 单文件上传大小上限（MB，1–102400） |
| `easytier.cli` | 空 | `easytier-cli` 可执行文件路径，留空则从 `PATH` 查找；找不到时组网页面入口隐藏 |
| `easytier.rpc_portal` | `127.0.0.1:15888` | `easytier-core` 的 RPC 地址，用于查询节点/对端/路由/流量 |
| `easytier.expose` | `false` | 开启后面板只监听 EasyTier 虚拟 IP，不再向公网暴露；取不到虚拟 IP 时启动失败 |
| `easytier.gh_proxy` | `https://ghfast.top/` | 安装 / 卸载 EasyTier 时下载官方脚本用的 GitHub 代理前缀，留空则直连官方地址 |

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
  },
  "files": {
    "root": "/srv/files",
    "max_upload_mb": 1024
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
./gomon --allow-destructive # 允许文件上传/删除等危险操作
./gomon --allow-kill        # 允许通过面板终止进程（默认关闭）
./gomon --files-root /srv/files --files-max-upload-mb 100  # 开启文件管理
./gomon --easytier-cli /usr/bin/easytier-cli   # 指定 easytier-cli 路径
./gomon --easytier-rpc 127.0.0.1:15888         # 指定 easytier-core RPC 地址
./gomon --easytier-expose                     # 只监听 EasyTier 虚拟 IP，面板不经公网暴露
./gomon --easytier-gh-proxy https://ghfast.top/  # 安装 EasyTier 时使用的 GitHub 代理
./gomon --insecure         # 允许无密码监听非回环地址（不推荐）
./gomon --once             # 打印一次采样后退出
./gomon --diagnose         # 离线体检后退出（无需启动服务）
./gomon --diagnose --json  # 体检报告 JSON
./gomon --version
```

## API

| 路径 | 说明 |
|---|---|
| `GET /` | 监控页面 |
| `GET /docker` | Docker 容器管理页面 |
| `GET /easytier` | EasyTier 组网页面 |
| `GET /files` | 文件管理页面 |
| `GET /network` | 端口与连接页面 |
| `GET /trend` | 历史趋势页面 |
| `GET /alerts` | 告警中心页面 |
| `GET /probes` | 拨测页面 |
| `GET /logs` | 日志查看页面 |
| `GET /login` / `POST /login` | 登录页与会话登录（同源表单） |
| `POST /logout` | 退出登录并清除会话 |
| `GET /api/meta` | 认证、危险操作开关、Docker（含项目启停）、文件管理与趋势能力探测 |
| `GET /api/net` | 网络快照：公网 IP、NAT 类型、网卡、路由、DNS、ARP、监听端口、TCP 状态、socket 与 conntrack |
| `GET /api/stat` | 基础指标快照 |
| `GET /api/health` | 健康报告：分数、等级、检查项；首轮采样完成前返回 503 |
| `GET /api/procs?sort=cpu&limit=30` | 进程列表，`sort ∈ cpu/mem/pid/name/stuck`；`stuck` 把疑似卡死进程排在最前 |
| `GET /api/proc?pid=123` | 单个进程详情（FD、IO、cgroup、启动时间、等待点等） |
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
| `GET /api/docker/compose/status` | 本机 `docker compose` 命令是否可用 |
| `POST /api/docker/compose/deploy` | 部署 Compose 项目，需 `X-Requested-With: gomon` 与 `allow_destructive`；请求体 `{"project":"名称","content":"compose 内容"}` 或 `{"project":"名称","file":"/绝对路径/compose.yaml"}`，可选 `dir` 指定相对路径基准目录 |
| `POST /api/docker/compose/down?project=名称` | 下线项目：移除该项目下的容器与网络（数据卷保留），需 `X-Requested-With: gomon` 与 `allow_destructive` |
| `GET /api/easytier/node` | 本机节点信息：网络名、虚拟 IP、主机名、Peer ID、版本、NAT 类型、公网地址、监听协议 |
| `GET /api/easytier/peers` | 组网对端列表：虚拟 IP、主机名、延迟、丢包、收发字节、隧道协议、NAT 类型 |
| `GET /api/easytier/routes` | 路由表：目标网段、下一跳、成本 |
| `GET /api/easytier/stats` | 累计流量：接收 / 发送字节数 |
| `GET /api/easytier/connectors` | 连接器列表：URL 与连接状态 |
| `GET /api/easytier/access` | 面板暴露状态：监听地址、虚拟 IP、组网访问地址、是否公网暴露、改绑提示 |
| `GET /api/easytier/install-status` | EasyTier 安装状态：本体/命令行工具是否安装、核心版本、服务状态、安装目录（只读，由后台采集器降频刷新） |
| `GET /api/easytier/config` | EasyTier 配置文件内容（`network_secret` 以占位符脱敏），含路径与最后修改时间（只读） |
| `POST /api/easytier/config` | 保存 EasyTier 配置文件，JSON `{"content":"配置文本","secret":"新密钥（留空表示不修改）"}`；需 `allow_destructive` 与 `X-Requested-With: gomon`，要求 root |
| `POST /api/easytier/install` | 用官方脚本安装 EasyTier，需 `allow_destructive` 与 `X-Requested-With: gomon`，要求 root |
| `POST /api/easytier/uninstall` | 用官方脚本卸载 EasyTier，需 `allow_destructive` 与 `X-Requested-With: gomon`，要求 root |
| `POST /api/easytier/expose?enabled=1\|0` | 开关「仅组网访问」：改写 `easytier.expose` 并重启 gomon，需 `allow_destructive` 与 `X-Requested-With: gomon` |
| `POST /api/easytier/connectors/add?url=` | 新增连接器（查询参数 `url`），需 `X-Requested-With: gomon` |
| `POST /api/easytier/connectors/remove?url=` | 移除连接器（查询参数 `url`），需 `X-Requested-With: gomon` |
| `GET /api/files?path=` | 列出根目录内指定目录（名称、大小、修改时间、是否目录） |
| `GET /api/files/download?path=` | 下载根目录内的普通文件，支持 Range |
| `POST /api/files/upload?path=` | multipart 上传到指定目录，需 `allow_destructive` 与 `X-Requested-With: gomon` |
| `POST /api/files/mkdir` | 新建目录，JSON `{path,name}`，需 `allow_destructive` |
| `POST /api/files/delete` | 删除文件或空目录，JSON `{path}`，需 `allow_destructive` |
| `POST /api/proc/kill` | 终止进程，表单 `pid` 与 `action`（`term`/`kill`），需 `proc.allow_kill` 与 `X-Requested-With: gomon`；PID 1 与面板自身进程受保护 |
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
  该能力只操作已存在的容器，不解析 compose 文件、不创建网络/卷。
- 启动 / 停止 / 重启容器（不提供删除容器与镜像管理）。
- 展开「详情」时懒加载该容器的 CPU、内存、网络、进程数，并拉取末尾 200 行日志（最多 64KB），日志支持手动刷新。

### Compose 部署与下线

开启 `allow_destructive` 后，Docker 页右上角出现「Compose 部署」入口：

- **部署**：填写项目名，粘贴 compose 内容，或指定主机上 compose 文件的绝对路径（二选一），点击「部署」。
  面板调用本机 `docker compose up -d` 完成编排，支持完整 Compose 规范（`depends_on`、`profiles`、`extends`、变量插值等）。
  项目名仅允许小写字母、数字、下划线与连字符；内联内容经标准输入传给 CLI，不会拼进命令行参数。
  compose 内容中的相对路径（bind mount、`env_file` 等）默认以 compose 文件所在目录为基准；
  使用内联内容时可填写「相对路径基准目录」指定该目录，留空则使用带项目名的临时目录。
- **下线**：项目分组标题处的「下线」按钮会停止并移除该项目下的全部容器与网络，**数据卷保留**。
  清理依据是 `com.docker.compose.project` 标签，因此外部网络（`external: true`）不会被误删。

两项操作都需要 `X-Requested-With: gomon` 请求头与同源校验，且受 `allow_destructive` 开关约束。
部署会拉取镜像，耗时较长，接口超时为 15 分钟。

实现上容器与网络查询使用标准库直连 Docker Engine API over unix socket；
compose 编排调用官方 `docker compose` 命令行（需本机已安装该插件），面板通过 `DOCKER_HOST` 指向同一守护进程。
运行用户需要具备 `docker` 组权限（等价于 root）：`install.sh` 检测到 socket 时会自动 `usermod -aG docker gomon`，
Docker 页面不可用时请先确认 socket 路径与权限。

## EasyTier 组网

访问 `/easytier`（顶栏「组网」）查看本机的 EasyTier 组网状态。依赖本机已安装 `easytier-cli`
且 `easytier-core` 正在运行；找不到 `easytier-cli` 时导航入口自动隐藏。

```json
{ "easytier": { "cli": "/usr/bin/easytier-cli", "rpc_portal": "127.0.0.1:15888", "expose": true } }
```

- **本机节点**：网络名称、虚拟 IP、主机名、Peer ID、版本、NAT 类型、公网地址与监听协议。
- **流量统计**：`easytier-core` 累计接收 / 发送字节数。
- **组网对端**：虚拟 IP、主机名、延迟、丢包率、收发字节、隧道协议与 NAT 类型。
- **路由表**：目标网段、下一跳与成本。
- **连接器**：列出 connector 的 URL 与连接状态，支持添加 / 移除。
- **面板访问方式**：显示组网访问地址、实际监听地址、是否仍被公网暴露与认证状态，
  并提供「一键隐藏（仅组网访问）」开关。
- **EasyTier 安装**：显示本体 / 命令行工具安装情况、核心版本、服务状态与安装目录，
  支持一键安装与卸载。

实现上通过 `easytier-cli -p <rpc> -o json` 调用本机 CLI 解析 JSON，不引入 SDK 与第三方依赖；
页面每 5 秒轮询一次，切到后台时暂停。

组网状态由后台协程每 10 秒采集一次写入快照，接口层只读快照，不现场 fork CLI；
安装状态需要执行 `easytier-core --version` 与 `systemctl`，代价更高，单独按 60 秒降频采集。
两者都走同一把 fork 锁串行执行，避免并发 fork 在 cgroup 内存上限下被内核杀掉。

### 用组网隐藏面板

组网的主要用途是让面板只经 EasyTier 虚拟 IP 访问，不直接暴露在公网：

```bash
./gomon --easytier-expose
```

开启后启动流程会先向 `easytier-core` 查询本机虚拟 IP，把监听地址从 `0.0.0.0` 切换到该地址
（如 `10.126.126.1:8080`），此后只能通过 `http://10.126.126.1:8080` 访问；取不到虚拟 IP 时
直接启动失败，不会退回公网监听。虚拟 IP 属于非回环地址，因此仍要求设置密码（或显式 `--insecure`）。

未开启该模式但监听在 `0.0.0.0` 时，启动日志与组网页面都会提示面板仍可被公网直接访问，
并给出改绑命令。

也可以在组网页面的「面板访问方式」卡片里点「一键隐藏（仅组网访问）」：面板会把
`easytier.expose` 写入配置文件后重启自身使其生效，改写只针对这一个键，
用户配置里的其它内容不受影响。

### 编辑 EasyTier 配置

组网页面的「配置文件」卡片可直接编辑 `/opt/easytier/config/default.conf`，
也就是 `easytier@default` 单元实际加载的那份 TOML。点「编辑配置」展开文本框，
改完点「保存并重启组网」。

保存流程：

1. 合并密钥：填了新密钥就替换 `network_secret`，留空则保留原值；
2. 语法校验：用 `easytier-core --check-config` 校验，**不通过就不写文件**；
3. 备份：原文件复制为 `default.conf.bak`；
4. 落盘：先写同目录临时文件再 `rename` 覆盖，保证原子性；
5. 重启：`systemctl restart easytier@default`，组网会短暂断开几秒。

关于密钥：`network_secret` 在页面上以占位符 `__GOMON_KEEP_SECRET__` 显示，
真实值不会出现在接口响应里。占位符表示「密钥未改动」，保存时保留原值；
想换密钥就在输入框里填新值，留空则不动。

注意：配置文件里启用了 `dhcp` 时，重启组网服务会重新分配虚拟 IP，
对端访问本机的地址会随之变化。组网暴露模式（`--easytier-expose`）下面板
会检测到 IP 变化并自动重启自己重新绑定；监听所有网卡时不受影响，
但从对端访问要用新的虚拟 IP。

配置文件编辑会改动系统状态，因此需要开启 `allow_destructive`、带
`X-Requested-With: gomon` 头并以 root 运行。

### 安装与卸载 EasyTier
组网页面的「EasyTier 安装」卡片可直接完成安装与卸载，无需手工敲命令。背后走的是
EasyTier 官方安装脚本，下载时优先走 GitHub 代理（默认 `https://ghfast.top/`），
代理不通则自动回退直连 `raw.githubusercontent.com`：

```bash
# 与页面按钮等价的手工命令
wget -O /tmp/easytier.sh "https://raw.githubusercontent.com/EasyTier/EasyTier/main/script/install.sh" \
  && sudo bash /tmp/easytier.sh install --gh-proxy https://ghfast.top/
```

安装 / 卸载需要 root 权限，且必须先开启 `allow_destructive`；接口会校验
`X-Requested-With: gomon` 与同源来源，防止被跨站触发。

安装脚本有两个需要注意的行为，面板已做对应处理：

- 脚本检测到已安装会直接退出并返回成功码，因此面板在执行前先检查安装目录，
  已安装时提示先卸载再重装，不会把「未安装」误报成「安装成功」。
- 脚本默认会把安装路径改写成 `<路径>/easytier` 子目录，面板统一追加
  `--skip-folder-fix`，保证装在 `/opt/easytier` 本身，卸载时也按同一路径清理。

代理地址可通过配置项 `easytier.gh_proxy` 或启动参数 `--easytier-gh-proxy` 调整。

安全边界：

- CLI 返回的节点配置里含 `network_secret`，解析阶段即被丢弃，只提取网络名称，绝不下发前端。
- 连接器写操作要求 `X-Requested-With: gomon` 与同源校验（CSRF）。
- 连接器地址按协议白名单校验（`tcp/udp/ws/wss/quic/tls/kcp/wg` + `host[:port]`），
  禁止路径、查询串、凭据与越界端口，非法地址返回 400。

## 文件管理

访问 `/files`（顶栏「文件」）浏览与传输服务器文件，功能需先配置根目录：

```json
{ "files": { "root": "/srv/files", "max_upload_mb": 1024 } }
```

- `files.root` 为空时功能关闭，页面与接口返回“未启用”；配置后启动时会解析为绝对路径，且必须是已存在目录。
- 浏览与下载始终可用；上传、新建目录、删除需 `allow_destructive=true`，否则返回 403。
- 所有路径都限制在根目录内：拒绝 `..`、绝对路径与指向根目录外的软链；上传先写临时文件再原子重命名，
  单文件受 `files.max_upload_mb` 限制，下载支持 Range。
- 若把 `files.root` 设为 `/`，则可管理整个系统。此时服务必须能以 root 读写 `/etc`、`/root` 等目录，
  安装脚本会要求二次确认，并生成以 root 运行、关闭 `ProtectSystem`/`ProtectHome`/`PrivateTmp` 等文件系统沙箱的 systemd 单元。
  这等同于把整台机器交给该面板，请务必使用强密码并限制监听地址。

## 进程管理与卡死检测

进程页除 CPU / 内存排序外，还支持「卡死优先」排序与按名称、命令行、等待点过滤。系统没有直接的“死锁”接口，
面板用三个信号交叉推断疑似卡死：

| 信号 | 来源 | 含义 |
|---|---|---|
| 状态与持续时长 | `/proc/<pid>/stat` 第 3 字段 | `D`（不可中断睡眠）说明进程卡在内核里，出不来 |
| 内核等待点 | `/proc/<pid>/wchan` | `futex_wait`、`mutex_lock`、`down_write` 等，说明在等锁 |
| 文件锁等待 | `/proc/locks` | 含 `->` 的行表示有进程持锁并在等待，可推导互等关系 |

判定规则：

- 非 `D` 状态一律不判（`S`/`R` 属于正常运行）。
- `D` 状态 + 正在等锁 + 持续 ≥ 5 秒 → 判定卡死（锁等待本身即是异常）。
- `D` 状态 + 持续 ≥ 60 秒 → 判定卡死（避免正常 IO 等待误报）。
- 仅出现在 `/proc/locks` 中等待文件锁的进程，直接标记卡死并提示等待原因。

命中判定的进程在列表中整行标红、显示「疑似卡死」标签，健康体检中作为 `proc_stuck` 检查项：
单个卡死扣 5 分记警告，**两个及以上同时卡死**更可能是互等死锁，记严重并扣 10 分。
判定只做提示，不会自动终止任何进程。

开启终止能力后，进程表每行出现「终止」按钮，前端二次确认后向 `/api/proc/kill` 提交 TERM 或 KILL：

```bash
./gomon --allow-kill          # 命令行临时开启
# 或配置文件 / 环境变量
{ "proc": { "allow_kill": true } }
GOMON_ALLOW_KILL=1
```

安全边界：

- 开关独立于 `allow_destructive`，默认关闭，不复用其他危险操作权限。
- 只支持终止（TERM/KILL），不支持暂停、恢复与调整优先级。
- PID 1、面板自身进程与父进程受保护，任何情况下都不会被终止。
- 接口必须通过 CSRF 校验（`X-Requested-With: gomon` + 同源 Origin/Referer），跨站请求返回 403。
- 终止请求需要面板进程对目标进程有权限（同一用户，或以 root 运行）。

## 端口占用自动回退

启动时若配置的端口已被占用，gomon 会自动向后尝试最多 20 个端口，并在日志与标准输出中打印实际监听地址：

```text
端口 8080 已被占用，自动改用 127.0.0.1:8081
gomon 1.0.0 | 监听 127.0.0.1:8081 | ...
```

若连续 20 个端口都不可用则启动失败，可用 `--port` 显式指定其他端口。
生产部署仍建议用 systemd 固定端口，由安装脚本提前检测占用。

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
- **CSRF**：登录/登出优先按 `Sec-Fetch-Site` 判断，回退校验 `Origin/Referer` 同源；Docker 等写操作额外要求 `X-Requested-With: gomon`。
- **默认不暴露**：默认仅监听 `127.0.0.1`；若监听非回环地址且未设置密码，程序**拒绝启动**。
- **暴力破解防护**：登录失败按 IP 统计，单 IP 60 秒内失败 10 次后返回 `429`（含 `Retry-After`）。
- **危险操作**：文件上传/删除等接口默认关闭，必须显式配置 `allow_destructive=true`。
- **响应头**：`Content-Security-Policy`（无 inline、无外域）、`X-Content-Type-Options`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`，不返回 `Server` 头。
- **接口收敛**：除登录/登出与 Docker、文件、EasyTier 的写操作外仅允许 `GET/HEAD`，不读取请求体，请求头上限 8KB，各阶段超时齐全。
- **WebSocket**：复用会话 Cookie 或 Basic Auth，校验 Origin 同源、客户端帧掩码与 16KB 消息上限，30 秒心跳、75 秒读超时；仅订阅白名单内的数据频道。
- **Docker 操作**：仅 `/api/docker/` 的写操作允许 `POST`，要求 `X-Requested-With: gomon` 且 Origin/Referer 同源（防 CSRF），容器 ID 与容器名白名单校验；日志与名称在前端一律以纯文本渲染。
- **Compose 部署**：部署与下线都会改动本机容器状态，因此除 CSRF 校验外还必须开启 `allow_destructive`，默认关闭。项目名按 `^[a-z0-9][a-z0-9_-]{0,62}$` 白名单校验；compose 文件必须是已存在的绝对路径且不含 `..`；内联内容经标准输入传给 `docker compose`，不拼接进命令行参数，请求体上限 1MB。下线按 `com.docker.compose.project` 标签清理容器与网络，数据卷保留，外部网络（无该标签）不受影响。
- **EasyTier 操作**：仅 `/api/easytier/connectors/add|remove`、`/api/easytier/install|uninstall`、`/api/easytier/expose` 允许 `POST`，同样要求 `X-Requested-With: gomon` 与同源校验；连接器地址按协议与 `host[:port]` 白名单校验，非法地址返回 400。CLI 返回的节点配置含 `network_secret`，解析时即丢弃、只保留网络名称，敏感字段绝不外泄到前端与接口响应。安装 / 卸载属于改动系统状态的操作，除 CSRF 外还需 `allow_destructive` 与 root 权限；卸载路径固定为 `/opt/easytier`，不接受外部传入任意路径。
- **进程加固**：systemd 单元启用 `NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome=read-only`、`PrivateTmp`、`RestrictAddressFamilies`、`MemoryMax=64M` 等。
- **文件管理收敛**：只能访问 `files.root` 之内的路径，接口对 `..`、绝对路径与指向根目录外的软链一律拒绝；上传采用流式写入与临时文件原子落盘，单文件受 `files.max_upload_mb` 限制；上传/新建/删除均要求 `X-Requested-With: gomon` 与同源校验。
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
- [x] 开启 `allow_destructive` 后可部署 Compose 项目并下线（容器与网络被移除、数据卷保留）
- [x] 组网页面可展示本机节点、对端、路由与流量，连接器可增删，非法地址被拒绝
- [x] 组网页面可查看 EasyTier 安装状态，可一键安装 / 卸载（非 root 或未开 `allow_destructive` 时拒绝）
- [x] 「一键隐藏」只改写 `easytier.expose` 并重启生效，用户配置的其它键不受影响
- [x] 文件管理可浏览、下载、上传、新建目录与删除，越界路径被拒绝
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

**组网页面打不开 / 提示未安装**：需要本机装有 `easytier-cli` 且 `easytier-core` 正在运行；
可用 `--easytier-cli` 指定路径、`--easytier-rpc` 指定 RPC 地址（默认 `127.0.0.1:15888`）。
也可以在组网页面的「EasyTier 安装」卡片里直接点「安装」（需 root 与 `allow_destructive`）。

**组网连上了但访问面板失败**：组网链路本身通常正常，先看组网页面「面板访问方式」卡片——
若显示「实际监听地址」为 `0.0.0.0:8080`，说明面板仍监听所有网卡，
点「一键隐藏（仅组网访问）」或用 `--easytier-expose` 只监听虚拟 IP；
若显示虚拟 IP 仍访问不通，再确认 `easytier-cli ping <对端虚拟IP>` 是否通。

**安装 EasyTier 报 403**：接口要求 `allow_destructive` 已开启，且 gomon 需以 root 运行；
报「已安装」说明 `/opt/easytier` 已有 EasyTier，先卸载再重装。
