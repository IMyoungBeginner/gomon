#!/usr/bin/env bash
# gomon 一键安装 / 卸载脚本（适用于 Debian/Ubuntu、CentOS/RHEL、Rocky 等 systemd 系统）
#
# 用法：
#   sudo bash install.sh                 # 交互式安装，逐项询问配置
#   sudo bash install.sh --uninstall     # 卸载
#   sudo bash install.sh --help          # 查看可配置项
#
# 非交互安装（CI / 自动化，stdin 不是终端时自动使用环境变量与默认值）：
#   sudo GOMON_PORT=9000 GOMON_USER=admin GOMON_PASSWORD=xxx \
#        GOMON_FILES_ROOT=/srv/files GOMON_ALLOW_DESTRUCTIVE=1 \
#        bash install.sh < /dev/null
set -euo pipefail

APP=gomon
PREFIX=/opt/gomon
CONF_DIR=/etc/gomon
CONF_FILE=$CONF_DIR/config.json
UNIT_FILE=/etc/systemd/system/gomon.service

info()  { printf '\033[36m[gomon]\033[0m %s\n' "$*"; }
warn()  { printf '\033[33m[gomon]\033[0m %s\n' "$*"; }
die()   { printf '\033[31m错误:\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
gomon 安装脚本

用法:
  sudo bash install.sh                 交互式安装
  sudo bash install.sh --upgrade       仅更新二进制并重启，保留现有配置
  sudo bash install.sh --reset-password 重置登录密码
  sudo bash install.sh --uninstall     卸载（保留你指定的文件管理目录）
  sudo bash install.sh --help          显示本帮助

交互式安装会依次询问:
  监听地址、监听端口、登录用户名、登录密码
  Docker Socket 路径
  是否允许危险操作（文件上传与删除）
  文件管理根目录、单文件上传上限

  文件管理根目录填 / 可管理整个系统，此时服务会以 root 运行并关闭文件系统沙箱，
  安装前需要额外二次确认；通常建议填 /srv/gomon-files 这类专用目录。

也可用环境变量提供默认值（交互时直接回车即采用）:
  GOMON_BIND                 监听地址，默认 0.0.0.0
  GOMON_PORT                 监听端口，默认 8080
  GOMON_USER                 登录用户名，默认 admin
  GOMON_PASSWORD             登录密码，留空则随机生成
  GOMON_DOCKER_SOCKET        Docker Socket，默认 /var/run/docker.sock
  GOMON_ALLOW_DESTRUCTIVE    1/true/yes 开启危险操作，默认关闭
  GOMON_ALLOW_KILL           1/true/yes 允许通过面板终止进程，默认关闭
  GOMON_FILES_ROOT           文件管理根目录，留空关闭文件管理
  GOMON_FILES_MAX_UPLOAD_MB  单文件上传上限（MB），默认 1024
  GOMON_EASYTIER_CLI         easytier-cli 路径，留空则从 PATH 自动查找
  GOMON_EASYTIER_RPC         easytier-core RPC 地址，默认 127.0.0.1:15888
  GOMON_EASYTIER_EXPOSE      设为 1 则服务只监听 EasyTier 虚拟 IP，面板不经公网暴露
  GOMON_BIN                  指定待安装的 gomon 二进制路径，默认自动查找
EOF
}

RESET_PASS=0
UNINSTALL=0
UPGRADE=0
case "${1:-}" in
  --help|-h) usage; exit 0 ;;
  --uninstall) UNINSTALL=1 ;;
  --upgrade) UPGRADE=1 ;;
  --reset-password) RESET_PASS=1 ;;
  "") ;;
  *) usage >&2; die "未知参数: $1" ;;
esac

[ "$(id -u)" -eq 0 ] || die "需要 root 权限，请使用 sudo bash install.sh"

INTERACTIVE=0
[ -t 0 ] && INTERACTIVE=1

# ---------- 重置密码 ----------
if [ "$RESET_PASS" -eq 1 ]; then
  [ -f "$CONF_FILE" ] || die "未找到配置文件 $CONF_FILE，请先执行 install.sh 安装"
  INTERACTIVE=0
  [ -t 0 ] && INTERACTIVE=1

  info "读取当前配置: $CONF_FILE"
  OLD_USER=$(python3 -c "import json;print(json.load(open('$CONF_FILE'))['user'])" 2>/dev/null || echo "admin")
  info "当前用户: $OLD_USER"

  if [ "$INTERACTIVE" -eq 1 ]; then
    read -r -p "新密码（留空自动生成）: " PASS || true
    echo
    if [ -z "$PASS" ]; then
      GEN_PASS=1
      if command -v openssl >/dev/null 2>&1; then
        PASS=$(openssl rand -hex 8)
      else
        PASS=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
      fi
    else
      read -r -s -p "再次确认新密码: " PASS2 || true
      echo
      [ "$PASS" = "$PASS2" ] || die "两次输入的密码不一致"
      GEN_PASS=0
    fi
  else
    PASS=${GOMON_PASSWORD:-}
    [ -z "$PASS" ] && die "非交互模式请通过 GOMON_PASSWORD=xxx 传递新密码"
    GEN_PASS=0
  fi

  SALT=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  HASH=$(printf '%s' "$SALT$PASS" | sha256sum | awk '{print $1}')

  # 用 python 精确更新 JSON，避免破坏其他字段
  python3 -c "
import json
with open('$CONF_FILE','r') as f: c=json.load(f)
c['salt']='$SALT'
c['password_hash']='$HASH'
with open('$CONF_FILE','w') as f: json.dump(c,f,indent=2,ensure_ascii=False)
" || die "更新配置文件失败"

  chmod 0600 "$CONF_FILE" 2>/dev/null || true
  info "密码已更新，重启服务中..."

  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet gomon; then
    systemctl restart gomon >/dev/null 2>&1 || true
    sleep 1
    info "服务已重启"
  fi

  echo
  info "密码重置完成"
  echo "  用户: $OLD_USER"
  if [ "$GEN_PASS" -eq 1 ]; then
    echo "  新密码: $PASS"
    echo "  （密码仅显示这一次，请立即妥善保存）"
  else
    echo "  新密码: 使用你刚才输入的密码"
  fi
  exit 0
fi

# ---------- 卸载 ----------
if [ "$UNINSTALL" -eq 1 ]; then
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
  info "文件管理目录中的数据未被删除，请自行按需清理"
  exit 0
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

# ---------- 升级 ----------
# 只替换二进制并重启，完全保留 /etc/gomon/config.json 与 systemd 单元。
if [ "$UPGRADE" -eq 1 ]; then
  [ -f "$CONF_FILE" ] || die "未找到配置文件 $CONF_FILE，请先执行 bash install.sh 完整安装"
  info "保留现有配置: $CONF_FILE"
  info "待安装二进制: $BIN"

  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet gomon; then
    info "停止 gomon 服务"
    systemctl stop gomon >/dev/null 2>&1 || true
  fi

  install -d -m 0755 "$PREFIX"
  install -m 0755 "$BIN" "$PREFIX/$APP.new"
  mv -f "$PREFIX/$APP.new" "$PREFIX/$APP"
  info "二进制已更新: $PREFIX/$APP"

  if [ -f "$UNIT_FILE" ]; then
    systemctl start gomon
    sleep 2
    if ! systemctl is-active --quiet gomon; then
      systemctl status gomon --no-pager || true
      die "服务启动失败，请查看上方日志"
    fi
    info "服务已重启"
    echo "  查看日志: journalctl -u gomon -f"
  else
    # 非 systemd 安装：重新拉起 nohup 进程。
    pkill -f "$PREFIX/$APP" >/dev/null 2>&1 || true
    nohup "$PREFIX/$APP" --config "$CONF_FILE" >/var/log/gomon.log 2>&1 &
    info "已后台重启，日志: /var/log/gomon.log"
  fi

  echo
  info "升级完成，配置未改动"
  exit 0
fi

# ---------- 交互式参数 ----------
ask() { # ask "提示" "默认值"
  local prompt=$1 def=$2 ans=""
  if [ "$INTERACTIVE" -eq 1 ]; then
    read -r -p "$prompt [$def]: " ans || true
  fi
  ans=$(printf '%s' "$ans" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
  printf '%s' "${ans:-$def}"
}

ask_secret() {
  local ans=""
  if [ "$INTERACTIVE" -eq 1 ]; then
    read -r -s -p "登录密码（留空自动生成）: " ans || true
    echo
  fi
  printf '%s' "${ans-}"
}

ask_yn() { # ask_yn "提示" y|n
  local prompt=$1 def=$2 hint ans=""
  if [ "$def" = "y" ]; then hint="Y/n"; else hint="y/N"; fi
  if [ "$INTERACTIVE" -eq 1 ]; then
    read -r -p "$prompt [$hint]: " ans || true
  fi
  ans=$(printf '%s' "$ans" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
  ans=${ans:-$def}
  case "$ans" in [Yy]*) return 0 ;; *) return 1 ;; esac
}

if [ "$INTERACTIVE" -eq 1 ]; then
  info "开始交互式安装，直接回车即采用方括号内的默认值"
else
  info "未检测到终端，使用环境变量与默认值进行非交互安装"
fi

BIND=$(ask "监听地址（0.0.0.0 允许远程访问）" "${GOMON_BIND:-0.0.0.0}")
[[ "$BIND" =~ ^[A-Za-z0-9.:_-]+$ ]] || die "监听地址格式不合法: $BIND"

PORT=$(ask "监听端口" "${GOMON_PORT:-8080}")
[[ "$PORT" =~ ^[0-9]+$ ]] || die "端口必须为数字: $PORT"
[ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "端口需在 1-65535 之间: $PORT"

USER_NAME=$(ask "登录用户名" "${GOMON_USER:-admin}")
[[ "$USER_NAME" =~ ^[A-Za-z0-9._-]{1,32}$ ]] || die "用户名只能包含字母、数字、点、下划线与短横线（1-32 位）"

PASS=${GOMON_PASSWORD:-}
GEN_PASS=0
if [ -z "$PASS" ]; then
  PASS=$(ask_secret)
fi
if [ -z "$PASS" ]; then
  if command -v openssl >/dev/null 2>&1; then
    PASS=$(openssl rand -hex 8)
  else
    PASS=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  fi
  GEN_PASS=1
fi

DOCKER_SOCK=$(ask "Docker Socket 路径" "${GOMON_DOCKER_SOCKET:-/var/run/docker.sock}")
[[ "$DOCKER_SOCK" =~ ^/[A-Za-z0-9/._-]*$ ]] || die "Docker Socket 必须是以 / 开头的合法路径: $DOCKER_SOCK"

# EasyTier 组网监控：CLI 路径留空则从 PATH 自动查找；RPC 地址留空使用默认 127.0.0.1:15888。
ET_CLI=${GOMON_EASYTIER_CLI:-}
ET_RPC=${GOMON_EASYTIER_RPC:-}
if [ -n "$ET_CLI" ]; then
  [ -x "$ET_CLI" ] || die "easytier-cli 不可执行: $ET_CLI"
fi
if [ -n "$ET_RPC" ]; then
  [[ "$ET_RPC" =~ ^[A-Za-z0-9.\-]+(:[0-9]{1,5})?$ ]] || die "EasyTier RPC 地址格式无效: $ET_RPC"
fi

# 组网暴露：开启后服务只监听 EasyTier 虚拟 IP，面板不经公网暴露。
ET_EXPOSE="false"
case "${GOMON_EASYTIER_EXPOSE:-}" in 1|true|TRUE|yes|YES) ET_EXPOSE="true" ;; esac
if [ "$ET_EXPOSE" = "true" ]; then
  command -v easytier-cli >/dev/null 2>&1 || [ -n "$ET_CLI" ] || die "未找到 easytier-cli，无法启用组网暴露模式"
fi

DEF_DESTRUCTIVE="n"
case "${GOMON_ALLOW_DESTRUCTIVE:-}" in 1|true|TRUE|yes|YES) DEF_DESTRUCTIVE="y" ;; esac
ALLOW_DESTRUCTIVE="false"
if ask_yn "是否允许危险操作（文件上传与删除）" "$DEF_DESTRUCTIVE"; then
  ALLOW_DESTRUCTIVE="true"
fi

DEF_KILL="n"
case "${GOMON_ALLOW_KILL:-}" in 1|true|TRUE|yes|YES) DEF_KILL="y" ;; esac
ALLOW_KILL="false"
if ask_yn "是否允许通过面板终止进程（发送 TERM/KILL）" "$DEF_KILL"; then
  ALLOW_KILL="true"
fi

FILES_ROOT=${GOMON_FILES_ROOT:-}
FULL_ROOT=0
if [ "$INTERACTIVE" -eq 1 ]; then
  read -r -p "文件管理根目录（留空关闭；填 / 管理整个系统）${FILES_ROOT:+ [$FILES_ROOT]}: " ans || true
  ans=$(printf '%s' "$ans" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
  FILES_ROOT=${ans:-$FILES_ROOT}
fi
if [ -n "$FILES_ROOT" ]; then
  case "$FILES_ROOT" in
    /*) ;;
    *) FILES_ROOT="$(pwd)/$FILES_ROOT" ;;
  esac
  FILES_ROOT=$(readlink -f "$FILES_ROOT" 2>/dev/null || printf '%s' "$FILES_ROOT")
  [[ "$FILES_ROOT" =~ ^/[A-Za-z0-9/._-]*$ ]] || die "文件管理目录必须是合法的绝对路径: $FILES_ROOT"
  [[ "$FILES_ROOT" =~ \.\. ]] && die "文件管理目录不能包含 .."
  # 整个根目录需要以 root 运行并关闭文件系统沙箱，安装前会二次确认。
  [ "$FILES_ROOT" = "/" ] && FULL_ROOT=1
fi

SVC_USER=gomon
SVC_GROUP=gomon
if [ "$FULL_ROOT" -eq 1 ]; then
  SVC_USER=root
  SVC_GROUP=root
fi

MAX_UPLOAD_MB=${GOMON_FILES_MAX_UPLOAD_MB:-1024}
if [ -n "$FILES_ROOT" ]; then
  MAX_UPLOAD_MB=$(ask "单文件上传上限（MB）" "$MAX_UPLOAD_MB")
  [[ "$MAX_UPLOAD_MB" =~ ^[0-9]+$ ]] || die "上传上限必须为数字: $MAX_UPLOAD_MB"
  [ "$MAX_UPLOAD_MB" -ge 1 ] && [ "$MAX_UPLOAD_MB" -le 102400 ] || die "上传上限需在 1-102400 MB 之间"
fi

# ---------- 确认 ----------
echo
info "即将安装 gomon，配置如下："
echo "  监听地址:       $BIND"
echo "  监听端口:       $PORT"
echo "  登录用户:       $USER_NAME"
echo "  登录密码:       $([ "$GEN_PASS" -eq 1 ] && echo '安装完成后自动生成' || echo '使用你输入的密码')"
echo "  Docker Socket:  $DOCKER_SOCK"
echo "  EasyTier:       $([ -n "$ET_CLI" ] && echo "$ET_CLI" || echo '从 PATH 查找') / RPC ${ET_RPC:-127.0.0.1:15888}"
echo "  组网暴露:       $([ "$ET_EXPOSE" = "true" ] && echo '开启（仅监听虚拟 IP）' || echo '关闭')"
echo "  危险操作:       $([ "$ALLOW_DESTRUCTIVE" = "true" ] && echo '开启' || echo '关闭')"
echo "  进程终止:       $([ "$ALLOW_KILL" = "true" ] && echo '开启' || echo '关闭')"
if [ -n "$FILES_ROOT" ]; then
  if [ "$FULL_ROOT" -eq 1 ]; then
    echo "  文件管理目录:   /（整个系统，服务以 root 运行并关闭文件系统沙箱）"
  else
    echo "  文件管理目录:   $FILES_ROOT"
  fi
  echo "  上传上限:       ${MAX_UPLOAD_MB} MB"
else
  echo "  文件管理:       关闭"
fi
echo
if [ "$INTERACTIVE" -eq 1 ]; then
  if [ "$FULL_ROOT" -eq 1 ]; then
    warn "你将允许网页面板以 root 身份读写整台机器，包括 /etc、/root 等目录。"
    warn "这等同于把系统完全交给该面板，请务必使用强密码并限制监听地址。"
    read -r -p "确认授予完整根目录管理权限？[y/N]: " ans || true
    case "${ans:-N}" in [Yy]*) ;; *) info "已取消安装"; exit 0 ;; esac
  fi
  read -r -p "确认按以上配置安装？[Y/n]: " ans || true
  case "${ans:-Y}" in [Nn]*) info "已取消安装"; exit 0 ;; esac
fi

# ---------- 停止旧实例 ----------
# 重装/升级时旧服务仍占用端口会让后面的端口检查误报“已被占用”，先停掉自身服务。
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet gomon; then
  info "检测到 gomon 服务正在运行，先停止以便重新安装"
  systemctl stop gomon >/dev/null 2>&1 || true
fi

# 兼容手动 / nohup 启动的 gomon：端口被同名进程占用时先停掉，避免误报“端口被占用”。
if command -v ss >/dev/null 2>&1; then
  HOLDER=$(ss -ltnpH "sport = :$PORT" 2>/dev/null | sed -n 's/.*pid=\([0-9][0-9]*\).*/\1/p' | head -n1)
  if [ -n "${HOLDER:-}" ]; then
    HOLDER_COMM=$(ps -p "$HOLDER" -o comm= 2>/dev/null | tr -d ' ')
    if [ "$HOLDER_COMM" = "gomon" ]; then
      info "端口 $PORT 被手动启动的 gomon（PID $HOLDER）占用，先停止"
      kill "$HOLDER" 2>/dev/null || true
      sleep 1
      if kill -0 "$HOLDER" 2>/dev/null; then kill -9 "$HOLDER" 2>/dev/null || true; fi
      sleep 0.3
    fi
  fi
fi

port_busy() {
  if command -v ss >/dev/null 2>&1; then
    ss -ltnH 2>/dev/null | awk '{print $4}' | grep -qE "[:.]$1\$"
  elif command -v netstat >/dev/null 2>&1; then
    netstat -ltn 2>/dev/null | awk '{print $4}' | grep -qE "[:.]$1\$"
  else
    return 1
  fi
}
port_busy "$PORT" && die "端口 $PORT 已被其他进程占用，请更换端口后重试"

SALT=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
HASH=$(printf '%s' "$SALT$PASS" | sha256sum | awk '{print $1}')

# ---------- 系统用户 ----------
if [ "$FULL_ROOT" -eq 0 ] && ! id -u gomon >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin gomon 2>/dev/null \
    || useradd -r -s /sbin/nologin gomon
fi

# ---------- Docker 支持 ----------
# Docker 页面通过 Socket 管理容器，非 root 运行需要 gomon 用户具备 docker 组权限。
if [ -S "$DOCKER_SOCK" ]; then
  if [ "$FULL_ROOT" -eq 1 ]; then
    info "服务以 root 运行，可直接访问 $DOCKER_SOCK"
  elif getent group docker >/dev/null 2>&1; then
    usermod -aG docker gomon 2>/dev/null || true
    info "已授予 gomon 用户 Docker 访问权限（docker 组权限等同于 root，请知悉风险）"
  else
    warn "未找到 docker 组，Docker 页面可能无权限访问容器"
  fi
else
  warn "未找到 $DOCKER_SOCK，Docker 页面将不可用"
fi

# ---------- 系统日志读取权限 ----------
# syslog/kern.log/auth.log 通常是 root:adm 0640，gomon 需加入 adm 组才能读取；不加只是日志页报权限不足。
if [ "$FULL_ROOT" -eq 0 ] && getent group adm >/dev/null 2>&1 && [ -f /var/log/syslog -o -f /var/log/kern.log -o -f /var/log/auth.log -o -f /var/log/messages ]; then
  usermod -aG adm gomon 2>/dev/null || true
  info "已授予 gomon 用户系统日志读取权限（adm 组）"
fi

# ---------- 文件管理目录 ----------
if [ -n "$FILES_ROOT" ] && [ "$FULL_ROOT" -eq 0 ]; then
  if [ -d "$FILES_ROOT" ]; then
    warn "文件管理目录已存在，未修改其归属与权限，请确保 gomon 用户可读写: $FILES_ROOT"
  else
    mkdir -p "$FILES_ROOT"
    chown gomon:gomon "$FILES_ROOT" 2>/dev/null || warn "无法将 $FILES_ROOT 归属改为 gomon，上传可能失败"
    chmod 0750 "$FILES_ROOT" 2>/dev/null || true
    info "已创建文件管理目录: $FILES_ROOT"
  fi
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
  "user": "$USER_NAME",
  "salt": "$SALT",
  "password_hash": "$HASH",
  "interval": 5,
  "proc_interval": 10,
  "disk_interval": 15,
  "proc_limit": 30,
  "trust_proxy": false,
  "docker_socket": "$DOCKER_SOCK",
  "allow_destructive": $ALLOW_DESTRUCTIVE,
  "proc": { "allow_kill": $ALLOW_KILL },
  "files": { "root": "$FILES_ROOT", "max_upload_mb": $MAX_UPLOAD_MB },
  "easytier": { "cli": "$ET_CLI", "rpc_portal": "$ET_RPC", "expose": $ET_EXPOSE },
  "disk": { "exclude": [] }
}
EOF
chown "$SVC_USER:$SVC_GROUP" "$CONF_FILE" 2>/dev/null || true
chmod 0600 "$CONF_FILE"

# ---------- systemd ----------
if ! command -v systemctl >/dev/null 2>&1; then
  info "未检测到 systemd，已安装到 $PREFIX/$APP"
  echo "请手动后台运行：nohup $PREFIX/$APP --config $CONF_FILE >/var/log/gomon.log 2>&1 &"
  exit 0
fi

# 文件管理目录需要可写；非整根模式在 ProtectSystem=strict 下需显式放行。
# 整根模式（files.root=/）以 root 运行，必须关闭文件系统相关沙箱，否则无法读写 /etc、/root 等。
RW_LINE=""
SANDBOX_LINES='ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
RestrictNamespaces=yes'
if [ "$FULL_ROOT" -eq 1 ]; then
  SANDBOX_LINES=""
  RW_LINE=""
elif [ -n "$FILES_ROOT" ]; then
  RW_LINE="ReadWritePaths=$FILES_ROOT"
fi

# 组网暴露模式下需等 easytier-core 先起来，虚拟 IP 才存在。
ET_UNIT_DEP=""
if systemctl list-unit-files 2>/dev/null | grep -q '^easytier@'; then
  ET_UNIT_DEP=" easytier@default.service"
fi

cat > "$UNIT_FILE" <<EOF
[Unit]
Description=gomon - lightweight Linux server monitor
After=network-online.target$ET_UNIT_DEP
Wants=network-online.target

[Service]
Type=simple
User=$SVC_USER
Group=$SVC_GROUP
ExecStart=$PREFIX/$APP --config $CONF_FILE
Restart=always
RestartSec=3
NoNewPrivileges=yes
$SANDBOX_LINES
LockPersonality=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallArchitectures=native
$RW_LINE
MemoryMax=256M
CPUQuota=50%
TasksMax=64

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
echo "  登录用户: $USER_NAME"
if [ "$GEN_PASS" -eq 1 ]; then
  echo "  登录密码: $PASS"
  echo "  （密码仅显示这一次，请立即妥善保存）"
else
  echo "  登录密码: 使用你输入的密码"
fi
echo "  配置文件: $CONF_FILE"
if [ -n "$FILES_ROOT" ]; then
  if [ "$FULL_ROOT" -eq 1 ]; then
    echo "  文件管理: /（整个系统，以 root 运行）"
  else
    echo "  文件管理: $FILES_ROOT（上传上限 ${MAX_UPLOAD_MB} MB）"
  fi
else
  echo "  文件管理: 关闭"
fi
echo "  查看日志: journalctl -u gomon -f"
echo "  卸载命令: sudo bash $0 --uninstall"
