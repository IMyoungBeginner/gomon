# AGENTS.md

本文件为在此仓库工作的编码助手提供项目约定。gomon 是一个面向个人 Linux 服务器的单机监控面板：
Go 单二进制 + 内嵌前端，无数据库、无第三方依赖、无外部请求。

## 构建与验证

```bash
make build     # 编译 ./gomon（CGO_ENABLED=0，静态链接）
make test      # go test ./...
make vet       # go vet ./...
make run       # 编译后执行 --once，打印一份采样 JSON
make build-all # 交叉编译 amd64 / arm64 / armv7
./gomon --once # 手动输出一次采集结果，便于核对
./gomon --diagnose        # 离线体检：健康分、异常项、建议、Top 进程
./gomon --diagnose --json # 体检 JSON；退出码 crit=2 / warn=1 / 正常=0
```

提交前必须全部通过：`gofmt -l cmd internal web`（应无输出）、`make build`、`make vet`、`make test`。
Go 版本为 1.21，`go.mod` 不应出现 `require` 依赖。

## 目录与职责

```
cmd/gomon/main.go        装配与启动（配置 -> 采集 -> 拨测 -> HTTP）
internal/config/         命令行 / 环境变量 / JSON 配置文件合并、校验、密码哈希
internal/model/          JSON 契约（前后端共享的数据结构）
internal/collect/        采集器：cpu / mem / disk / net / proc / services / stun（含卡死判定与进程终止）
internal/health/         健康评分引擎与文本报告（CLI 体检与 /api/health 共用）
internal/alert/          告警规则评估与 webhook 通知
internal/probe/          HTTP / TCP 拨测
internal/docker/         Docker Engine API 客户端（直连 unix socket，无 SDK）+ Compose 部署（调用 docker compose CLI）
internal/easytier/       EasyTier 组网监控（调用 easytier-cli 解析 JSON，无 SDK）与配置文件编辑
internal/server/         路由、中间件、认证、限流、Docker / EasyTier / 文件 / 日志 / 导出
web/                     go:embed 内嵌前端（embed.go + 页面 / 脚本 / 样式）
install.sh               交互式安装 / 卸载脚本
```

## 架构约束

- **零第三方依赖**：只用标准库。不要新增 `go.sum` 或外部模块；Docker 通过 unix socket 手写 HTTP 协议。
- **单写多读**：采集在独立 goroutine 完成，结果整体写入 `atomic.Value`；HTTP 与 WebSocket 只做无锁读取。
- **分层单向依赖**：`server` 只依赖 `Source` / `DockerSource` / `EasyTierSource` 接口，`collect` 只依赖 `model`，便于用假数据测试。
- **前端完全内嵌**：所有页面、脚本、样式必须加入 [web/embed.go](web/embed.go) 的 `go:embed` 列表；新页面还需在
  [server.go](internal/server/server.go) 的 `pageSpecs` 注册并添加路由。禁止引用任何外部 CDN 或第三方资源。
- **采样降频**：基础指标 5s、进程 10s、磁盘 15s；新增重采集项应使用独立且更长的间隔。
- **健康评分单一实现**：评分规则只写在 `internal/health`，由采集器缓存为 `model.HealthReport`；
  HTTP `Source.Health()` 与 `gomon --diagnose` 都必须复用它，禁止在前端或 main 中另写评分逻辑。
- **体检优先于服务**：`--diagnose` 走离线分支，不启动监听、不执行外部探测，输出后按严重级别退出。
- **死锁判定只在 `collect` 实现**：Linux 没有死锁接口，卡死判定由 `collect/stuck.go` 的纯函数
  （`judgeStuck` / `parseLocks`）根据「状态位 + 持续时长 + `/proc/<pid>/wchan` 等待点 + `/proc/locks` 锁等待」
  推断，前端与 `health` 只能消费 `model.Proc.Stuck` / `StuckReason`，不得另写判定逻辑。
- **进程终止契约在 `model`**：`model.KillAction`（`term`/`kill`）是 JSON 契约层类型，`server` 只依赖 `model`，
  禁止让 `server` 直接依赖 `collect`（会破坏分层）。
- **外部工具调用收敛**：`internal/easytier` 通过 `easytier-cli -p <rpc> -o json` 取数据，只用标准库 `os/exec`，
  不引入 SDK；`server` 侧只依赖 `EasyTierSource` 接口，便于用桩件测试。
- **EasyTier 安装 / 卸载只走官方 `install.sh`**，不自行拼装安装逻辑；脚本参数拼装集中在
  `Installer.installArgs` / `uninstallArgs`，改动脚本行为时先改这两处并补测试。
- **Compose 编排只走官方 `docker compose` CLI**，不自行解析 YAML：Compose 规范由官方实现维护，
  自己解析容易与 CLI 行为偏差。内联内容经标准输入传给 CLI（`-f -`），不得拼进命令行参数。
- **Compose 下线按标签清理**：`com.docker.compose.project` 标签是唯一依据，只移除该项目的容器与网络，
  数据卷保留（与 `compose down` 语义一致），外部网络（无该标签）不受影响。

## 安全不变量（不得破坏）

- 默认仅监听 `127.0.0.1`；监听非回环地址且未设置密码时必须拒绝启动，除非显式 `--insecure`。
- `/healthz` 免鉴权探活，且不泄露敏感信息。
- 所有写操作（Docker 启停、文件上传/删除等）必须调用 `csrfOK`：校验
  `X-Requested-With: gomon` 与同源 `Origin` / `Referer`；无自定义头的表单提交用 `sameOrigin`。
- 破坏性操作受 `allow_destructive` 总开关约束，关闭时返回 403。
- **Compose 部署与下线属破坏性操作**：除 `allow_destructive` 外还必须通过 `csrfOK`；
  项目名按 `^[a-z0-9][a-z0-9_-]{0,62}$` 校验，compose 文件必须是已存在的绝对路径且不含 `..`，
  请求体上限 1MB。校验顺序固定为「开关 → CSRF → 参数合法性 → 执行」。
- 进程终止由独立开关 `proc.allow_kill` 控制，默认关闭，且不复用 `allow_destructive`；
  只支持 TERM/KILL，不支持 STOP/CONT 或 renice。PID 1、面板自身进程与父进程受保护，任何情况都不得终止。
- 端口占用不得导致启动失败：监听失败且原因为 `EADDRINUSE` 时自动向后尝试最多 20 个端口，并打印实际监听地址。
- 文件管理路径必须经过 `Clean`、`Rel`、`EvalSymlinks` 三重校验，拒绝 `..`、绝对路径与指向根目录外的软链；
  上传先写临时文件再原子落盘。
- 认证失败按 IP 限流（1 分钟 10 次）；认证采用会话 Cookie + Basic Auth 双模式，会话重启失效。
- `--diagnose` 可以跳过 `files.root` 与「非回环无密码」的启动校验，但该豁免只能作用于离线体检分支，
  不得放宽普通启动路径；体检模式也不能监听端口或写文件。
- 静态资源设置 `Cache-Control: no-cache`，避免升级后浏览器使用旧缓存。
- EasyTier 敏感信息隔离：`easytier-cli node` 的输出含节点配置（内有 `network_secret`），
  必须在 `internal/easytier` 解析阶段丢弃，只保留网络名称等非敏感字段；结构体不得出现 secret 字段。
- EasyTier 写操作（连接器增删）必须走 `csrfOK`，且连接器地址按协议白名单 + `host[:port]` 校验，
  拒绝路径、查询串、凭据与越界端口。
- EasyTier 安装 / 卸载 / 暴露开关属于改动系统状态的操作，除 `csrfOK` 外还必须受
  `allow_destructive` 约束；安装与卸载要求 root，卸载路径固定为 `/opt/easytier`，
  不得接受外部传入任意路径。
- EasyTier 配置文件编辑同样属于改动系统状态的操作，除 `csrfOK` 外还必须受
  `allow_destructive` 约束并要求 root；配置路径固定为
  `/opt/easytier/config/default.conf`（对应 `easytier@default` 单元），
  不得接受外部传入任意路径。
- 配置文件的 `network_secret` 读取时必须替换为占位符，真实密钥不得出现在接口响应里；
  保存时占位符表示保留原值，只有显式传入新密钥才替换。
- 配置文件落盘前必须用 `easytier-core --check-config` 校验语法，不通过就不写文件；
  写入前备份原文件，并用「临时文件 + rename」保证原子性。
- 配置改写必须「外科式」只改目标键：写 `easytier.expose` 时不得把结构体默认值
  全量回写进用户的配置文件，也不得覆盖用户自己写的同名子键。
- 官方安装脚本有两个必须显式规避的行为：已安装时 `exit 0`（须预检，否则把未安装
  误报成成功）；默认把安装路径改写成 `<路径>/easytier` 子目录（须加 `--skip-folder-fix`，
  否则装的位置与卸载清理的路径都不对）。
- 组网暴露模式（`--easytier-expose`）必须先取到虚拟 IP 才能切监听地址；取不到就启动失败，
  不得静默退回 `0.0.0.0`。虚拟 IP 属非回环地址，仍受「非回环无密码拒绝启动」约束。
- 面板仍监听所有网卡时，启动日志与 `/api/easytier/access` 都要给出公网暴露提示与改绑建议。

## 编码约定

- 注释使用中文；导出的类型、函数、字段需有说明性注释。
- HTTP 处理统一使用 `writeJSON` 输出，错误信息不要回显内部路径或敏感内容。
- 新增配置项时必须同步：`config.Config` 字段、默认值、命令行 flag、校验逻辑、`README.md` 配置表；
  若安装脚本可配置，还需同步 `install.sh` 与对应 `GOMON_*` 环境变量。优先级：命令行 > 环境变量 > 配置文件 > 默认值。
- Docker 请求首次通过 `/version` 协商 API 版本，失败回退无版本路径；日志使用 8 字节多路复用帧解码，失败回退原始文本。
- 新增页面遵循现有模式：`web/<name>.html` + `<name>.js`，复用 `layout.html` 与 `style.css` 的暗色语义 token。
- 健康检查新增规则时：阈值与扣分用表驱动常量、按类别封顶后再 clamp 0-100；`info` 只提示不扣分；
  网卡错误/丢包必须用 `prev` 快照做增量，并跳过 `docker0`、`virbr*`、`veth*` 等虚拟网卡。
  进程卡死计入 `proc` 类别（封顶 10 分）：单个卡死 warn 扣 5 分，两个及以上 crit 扣 10 分。
- 健康报告属于 JSON 契约，类型放在 `internal/model`，`Checks` 保证非 nil；`warn/crit` 才计入 `issues`。
- HTTP 与前端交互的接口在 `handlers.go` 增加 `handleXxx` 并在 `server.go` 注册；健康接口未完成首轮采样时返回 503。
- Compose 相关接口放在 `internal/server/compose.go`，走 `/api/docker/compose/` 前缀；
  部署输出只保留末尾 32KB，错误信息不回显内部路径或敏感内容。
- 进程相关接口写操作放在 `internal/server/proc.go`；校验顺序固定为「开关 → CSRF → 参数合法性 → 执行」，
  开关判断必须在参数校验之前，关闭时直接返回 403。
- 卡死判定阈值用表驱动常量（等锁 5 秒、单纯 D 状态 60 秒）；`D` 状态之外的任何状态都不判定卡死。
- 保持简洁，不做与任务无关的重构；不引入向后兼容的冗余代码。

## 测试

- 使用标准库 `testing`，优先表驱动；HTTP 相关用 `httptest`。
- 采集逻辑应拆出纯函数以便测试（参考 [collect/collect_test.go](internal/collect/collect_test.go)）。
- 新增功能或修复缺陷需补充对应测试，尤其是路径校验、CSRF、认证、配置解析等安全相关逻辑。
- 健康评分测试放在 [health/health_test.go](internal/health/health_test.go)，覆盖未就绪、分级阈值、
  分数边界、网卡增量与计数回退、虚拟网卡排除；接口测试参考 [server/health_test.go](internal/server/health_test.go)。
- 卡死判定与进程终止的纯函数测试放在 [collect/stuck_test.go](internal/collect/stuck_test.go)，
  覆盖非 D 状态不判、临界时长（5/60 秒）、`/proc/locks` 解析与受保护 PID 拒绝；
  进程终止接口测试放在 [server/proc_test.go](internal/server/proc_test.go)，覆盖开关关闭、缺 CSRF、非法 PID/action。
- 端口监听回退测试放在 [server/port_test.go](internal/server/port_test.go)，覆盖端口占用自动改用与地址占用识别。
- Compose 纯函数测试放在 [docker/compose_test.go](internal/docker/compose_test.go)，覆盖项目名校验、
  compose 来源二选一、文件路径校验与参数拼装；接口测试放在 [server/compose_test.go](internal/server/compose_test.go)，
  覆盖未开 `allow_destructive`、缺 CSRF 头、非法项目名与正常部署 / 下线路径。
- EasyTier 解析测试放在 [easytier/easytier_test.go](internal/easytier/easytier_test.go)，覆盖网络名解析、
  虚拟 IP 去掩码、NAT 类型映射、未安装 / 不可用错误映射，以及「序列化结果不含 network_secret」；
  接口测试放在 [server/easytier_test.go](internal/server/easytier_test.go)，覆盖连接器 URL 白名单、缺 CSRF、
  未安装时的 503，以及 `/api/easytier/access` 的公网暴露判定；
  虚拟 IP 绑定校验测试放在 [config/config_test.go](internal/config/config_test.go)，覆盖无密码拒绝绑定非回环地址。
- 安装 / 卸载脚本测试放在 [easytier/install_test.go](internal/easytier/install_test.go)，覆盖代理优先与直连回退、
  脚本权限、输出提炼，以及官方脚本的 `--skip-folder-fix` 参数与卸载参数顺序；
  配置改写测试放在 [config/easytier_test.go](internal/config/easytier_test.go)，覆盖只改 `expose` 键、
  保留用户自定义键与 `easytier` 段内其它键、保持文件权限。
- 配置文件编辑测试放在 [easytier/config_test.go](internal/easytier/config_test.go)，覆盖密钥脱敏与还原、
  新密钥写入与补键、语法校验失败不落盘、备份生成、路径固定；接口测试补在
  [server/easytier_test.go](internal/server/easytier_test.go)，覆盖缺 CSRF、未开 `allow_destructive`
  与非法请求体。

## 不要提交

构建产物 `gomon`、`dist/`、`bin/`，本地配置 `*.local.json`，日志与临时文件 `*.log`、`*.tmp`，以及编辑器目录
（见 `.gitignore`）。
