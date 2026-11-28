#!/usr/bin/env bash
# gomon 一键安装 / 卸载脚本（适用于 Debian/Ubuntu、CentOS/RHEL、Rocky 等 systemd 系统）
# 用法：
#   sudo bash install.sh                 # 交互式安装
#   sudo GOMON_PORT=9000 GOMON_PASSWORD=xxx bash install.sh
#   sudo bash install.sh --uninstall     # 卸载
set -euo pipefail

APP=gomon
PREFIX=/opt/gomon
CONF_DIR=/etc/gomon
CONF_FILE=$CONF_DIR/config.json
UNIT_FILE=/etc/systemd/system/gomon.service

info()  { printf '\033[36m[gomon]\033[0m %s\n' "$*"; }
die()   { printf '\033[31m错误:\033[0m %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "需要 root 权限，请使用 sudo bash install.sh"

# ---------- 卸载 ----------
if [ "${1:-}" = "--uninstall" ]; then
  if command -v systemctl >/dev/null 2>&1; then
    systemctl disable --now gomon >/dev/null 2>&1 || true
  fi
  # 兼容非 systemd 方式（nohup）启动的手动进程
  pkill -f "$PREFIX/$APP" >/dev/null 2>&1 || true
  rm -f "$UNIT_FILE"
  command -v systemctl >/dev/null 2>&1 && systemctl daemon-reload >/dev/null 2>&1 || true
  rm -rf "$PREFIX" "$CONF_DIR"
  # 非 systemd 安装会写 /var/log/gomon.log
  rm -f /var/log/gomon.log /var/log/gomon.log.*
  if id gomon >/dev/null 2>&1; then userdel gomon >/dev/null 2>&1 || true; fi
  if getent group gomon >/dev/null 2>&1; then groupdel gomon >/dev/null 2>&1 || true; fi
  info "已卸载 gomon：服务、二进制、配置、日志与系统用户均已清理"
  exit 0
fi

# ---------- 停止旧实例 ----------
# 重装/升级时旧服务仍占用端口会让后面的端口检查误报“已被占用”，先停掉自身服务。
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet gomon; then
  info "检测到 gomon 服务正在运行，先停止以便重新安装"
  systemctl stop gomon >/dev/null 2>&1 || true
fi

# ---------- 定位二进制 ----------
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64)        GOARCH=amd64 ;;
  aarch64|arm64)       GOARCH=arm64 ;;
  armv7l|armv7*)       GOARCH=armv7 ;;
  *) die "不支持的 CPU 架构: $ARCH" ;;
esac

BIN=${GOMON_BIN:-}
if [ -z "$BIN" ]; then
  if [ -x "./$APP" ]; then
    BIN="./$APP"
  elif [ -x "dist/gomon-linux-$GOARCH" ]; then
    BIN="dist/gomon-linux-$GOARCH"
  else
    die "未找到二进制文件，请先执行 make build，或通过 GOMON_BIN=/path/to/gomon 指定"
  fi
fi

# ---------- 交互参数 ----------
PORT=${GOMON_PORT:-8080}
BIND=${GOMON_BIND:-0.0.0.0}

if [ -t 0 ]; then
  read -r -p "监听端口 [$PORT]: " ans || true
  PORT=${ans:-$PORT}
  read -r -p "监听地址（0.0.0.0 允许远程访问）[$BIND]: " ans || true
  BIND=${ans:-$BIND}
fi

case "$PORT" in
  ''|*[!0-9]*) die "端口必须为数字: $PORT" ;;
esac

port_busy() {
  if command -v ss >/dev/null 2>&1; then
    ss -ltnH 2>/dev/null | awk '{print $4}' | grep -qE "[:.]$1\$"
  elif command -v netstat >/dev/null 2>&1; then
    netstat -ltn 2>/dev/null | awk '{print $4}' | grep -qE "[:.]$1\$"
  else
    return 1
  fi
}
port_busy "$PORT" && die "端口 $PORT 已被占用，请通过 GOMON_PORT=其他端口 重新执行"

# ---------- 密码 ----------
PASS=${GOMON_PASSWORD:-}
GEN_PASS=0
if [ -z "$PASS" ]; then
  if command -v openssl >/dev/null 2>&1; then
    PASS=$(openssl rand -hex 8)
  else
    PASS=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  fi
  GEN_PASS=1
fi
SALT=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
HASH=$(printf '%s' "$SALT$PASS" | sha256sum | awk '{print $1}')

# ---------- 系统用户 ----------
if ! id -u gomon >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin gomon 2>/dev/null \
    || useradd -r -s /sbin/nologin gomon
fi

# ---------- Docker 支持 ----------
# Docker 页面通过 /var/run/docker.sock 管理容器，需要 gomon 用户具备 docker 组权限。
DOCKER_SOCK=${GOMON_DOCKER_SOCKET:-/var/run/docker.sock}
if [ -S "$DOCKER_SOCK" ]; then
  if getent group docker >/dev/null 2>&1; then
    usermod -aG docker gomon 2>/dev/null || true
    info "已授予 gomon 用户 Docker 访问权限（docker 组权限等同于 root，请知悉风险）"
  else
    info "警告: 未找到 docker 组，Docker 页面可能无权限访问容器"
  fi
fi

# ---------- 系统日志读取权限 ----------
# syslog/kern.log/auth.log 通常是 root:adm 0640，gomon 需加入 adm 组才能读取；不加只是日志页报权限不足。
if getent group adm >/dev/null 2>&1 && [ -f /var/log/syslog -o -f /var/log/kern.log -o -f /var/log/auth.log -o -f /var/log/messages ]; then
  usermod -aG adm gomon 2>/dev/null || true
  info "已授予 gomon 用户系统日志读取权限（adm 组）"
fi

# ---------- 安装文件 ----------
# 目录必须对 gomon 用户可进入（x 位），否则 systemd 启动会报 203/EXEC。
# 配置文件本身是 0600 gomon，目录 0755 不会泄露内容。
install -d -m 0755 "$PREFIX" "$CONF_DIR"
install -m 0755 "$BIN" "$PREFIX/$APP"

cat > "$CONF_FILE" <<EOF
{
  "host": "$BIND",
  "port": $PORT,
  "user": "admin",
  "salt": "$SALT",
  "password_hash": "$HASH",
  "interval": 5,
  "proc_interval": 10,
  "disk_interval": 15,
  "proc_limit": 30,
  "trust_proxy": false,
  "docker_socket": "$DOCKER_SOCK",
  "disk": { "exclude": [] }
}
EOF
chown gomon "$CONF_FILE" 2>/dev/null || true
chmod 0600 "$CONF_FILE"

# ---------- systemd ----------
if ! command -v systemctl >/dev/null 2>&1; then
  info "未检测到 systemd，已安装到 $PREFIX/$APP"
  echo "请手动后台运行：nohup $PREFIX/$APP --config $CONF_FILE >/var/log/gomon.log 2>&1 &"
  exit 0
fi

cat > "$UNIT_FILE" <<EOF
[Unit]
Description=gomon - lightweight Linux server monitor
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=gomon
Group=gomon
ExecStart=$PREFIX/$APP --config $CONF_FILE
Restart=always
RestartSec=3
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
RestrictNamespaces=yes
LockPersonality=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallArchitectures=native
MemoryMax=64M
CPUQuota=20%
TasksMax=32

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable --now gomon >/dev/null 2>&1
sleep 2
if ! systemctl is-active --quiet gomon; then
  systemctl status gomon --no-pager || true
  die "服务启动失败，请查看上方日志"
fi

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
if [ "$BIND" = "127.0.0.1" ] || [ "$BIND" = "localhost" ] || [ -z "$IP" ]; then
  IP=127.0.0.1
fi

echo
info "安装完成，服务已启动并设置为开机自启"
echo "  访问地址: http://$IP:$PORT"
echo "  登录用户: admin"
if [ "$GEN_PASS" -eq 1 ]; then
  echo "  登录密码: $PASS"
  echo "  （密码仅显示这一次，请立即妥善保存）"
else
  echo "  登录密码: 使用你通过 GOMON_PASSWORD 指定的密码"
fi
echo "  配置文件: $CONF_FILE"
echo "  查看日志: journalctl -u gomon -f"
echo "  卸载命令: sudo bash $0 --uninstall"
