#!/system/bin/sh
# GuluDrive Android 启动脚本（需 root）
# 用法：在 MT 管理器里以 root 执行本脚本，或： su -c "sh /path/to/start.sh"

set -u

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

if [ -n "${GULU_HOME:-}" ]; then
  DATA_DIR="$GULU_HOME"
elif [ -d /data/adb ] && [ -w /data/adb ]; then
  DATA_DIR=/data/adb/guludrive
else
  DATA_DIR=/data/local/tmp/guludrive
fi
mkdir -p "$DATA_DIR" || { echo "无法创建目录: $DATA_DIR"; exit 1; }

# 可选配置：在脚本目录或数据目录放 config.env，例如 GULU_DNS="192.168.1.1 8.8.8.8"
[ -f "$SCRIPT_DIR/config.env" ] && . "$SCRIPT_DIR/config.env" 2>/dev/null
[ -f "$DATA_DIR/config.env" ] && . "$DATA_DIR/config.env" 2>/dev/null

ARCH=$(uname -m 2>/dev/null)
case "$ARCH" in
  aarch64|arm64) ;;
  *) echo "本包仅支持 Android arm64 (aarch64)，当前: $ARCH"; exit 1 ;;
esac

if [ "$(id -u 2>/dev/null)" != "0" ]; then
  echo "需要 root 权限：请在 MT 管理器里以 root 身份执行本脚本"
  exit 1
fi

# 1) 安装二进制到可执行目录（/sdcard 通常是 noexec，不能直接运行）
if [ "$SCRIPT_DIR" != "$DATA_DIR" ]; then
  for f in guludrive dnsfix; do
    if [ -f "$SCRIPT_DIR/$f" ]; then
      cp -f "$SCRIPT_DIR/$f" "$DATA_DIR/$f" || { echo "复制 $f 失败"; exit 1; }
    fi
  done
fi
for f in guludrive dnsfix; do
  [ -f "$DATA_DIR/$f" ] || { echo "缺少文件: $DATA_DIR/$f"; exit 1; }
  chmod 755 "$DATA_DIR/$f" || exit 1
done

is_running() {
  [ -f "$1" ] || return 1
  p=$(cat "$1" 2>/dev/null)
  [ -n "$p" ] || return 1
  kill -0 "$p" 2>/dev/null || return 1
  n=${1##*/}
  n=${n%.pid}
  exe=$(readlink "/proc/$p/exe" 2>/dev/null)
  case "$exe" in
    */"$n"|*/"$n (deleted)") return 0 ;;
    *) return 1 ;;
  esac
}

# 2) 生成 Android 系统 CA 证书合并包（纯 Go 的 linux 构建默认找不到 Android 证书目录）
CA_BUNDLE="$DATA_DIR/ca-bundle.pem"
: > "$CA_BUNDLE"
for d in /apex/com.android.conscrypt/cacerts /system/etc/security/cacerts /data/misc/keychain/certs-added; do
  [ -d "$d" ] || continue
  for f in "$d"/*; do
    [ -f "$f" ] || continue
    cat "$f" >> "$CA_BUNDLE" 2>/dev/null
    printf '\n' >> "$CA_BUNDLE"
  done
done
if [ -s "$CA_BUNDLE" ]; then
  echo "CA 证书包: $CA_BUNDLE ($(wc -c < "$CA_BUNDLE") 字节)"
else
  rm -f "$CA_BUNDLE"
  echo "警告: 未在系统中找到 CA 证书，HTTPS 连接可能失败"
fi

# 3) 收集系统 DNS（Android 没有 /etc/resolv.conf，纯 Go 二进制默认会查 127.0.0.1:53）
detect_dns() {
  SYS=""
  for p in net.dns1 net.dns2 net.dns3 net.dns4; do
    v=$(getprop "$p" 2>/dev/null)
    case "$v" in
      [0-9]*.[0-9]*.[0-9]*.[0-9]*) SYS="$SYS $v" ;;
    esac
  done
  d=$(dumpsys connectivity 2>/dev/null \
    | sed -n 's/.*DnsAddresses:[[:space:]]*\[\([^]]*\)\].*/\1/p' \
    | tr ',' '\n' \
    | sed 's/^[[:space:]]*//; s/[[:space:]]*$//; s#^/##' \
    | grep -E '^([0-9]{1,3}(\.[0-9]{1,3}){3}|[0-9a-fA-F]*:[0-9a-fA-F:]+)$')
  SYS="$SYS $d"

  V4=""; V6=""
  for x in $SYS; do
    case "$x" in
      *:*) case "$x" in fe80:*|::*) ;; *) V6="$V6 $x" ;; esac ;;
      *) V4="$V4 $x" ;;
    esac
  done

  # 顺序：系统 IPv4 DNS -> 系统 IPv6 DNS -> 手动配置 GULU_DNS -> 公共 DNS 兜底
  ALL="$V4 $V6 ${GULU_DNS:-} 223.5.5.5 119.29.29.29 8.8.8.8 1.1.1.1"
  OUT=""
  for x in $ALL; do
    case " $OUT " in
      *" $x "*) ;;
      *) OUT="$OUT $x" ;;
    esac
  done
  echo $OUT
}

# 4) 启动本地 DNS 转发器（监听 127.0.0.1:53 与 [::1]:53）
if is_running "$DATA_DIR/dnsfix.pid"; then
  echo "dnsfix 已在运行 (PID $(cat "$DATA_DIR/dnsfix.pid"))"
else
  DNS_LIST=$(detect_dns)
  DNS_CSV=$(echo $DNS_LIST | tr ' ' ',')
  echo "DNS 上游: $DNS_LIST"
  rm -f "$DATA_DIR/dnsfix.log"
  nohup "$DATA_DIR/dnsfix" -listen "127.0.0.1:53,[::1]:53" -upstream "$DNS_CSV" \
    >>"$DATA_DIR/dnsfix.log" 2>&1 </dev/null &
  echo $! > "$DATA_DIR/dnsfix.pid"
  sleep 1
  if ! is_running "$DATA_DIR/dnsfix.pid"; then
    echo "dnsfix 启动失败，日志:"
    tail -n 20 "$DATA_DIR/dnsfix.log" 2>/dev/null
    rm -f "$DATA_DIR/dnsfix.pid"
    exit 1
  fi
  echo "dnsfix 已启动 (PID $(cat "$DATA_DIR/dnsfix.pid"))"
fi

# 5) 启动 GuluDrive
if is_running "$DATA_DIR/guludrive.pid"; then
  echo "GuluDrive 已在运行 (PID $(cat "$DATA_DIR/guludrive.pid"))"
else
  rm -f "$DATA_DIR/guludrive.log"
  if [ -f "$CA_BUNDLE" ]; then
    export SSL_CERT_FILE="$CA_BUNDLE"
  fi
  export SSL_CERT_DIR="/system/etc/security/cacerts:/apex/com.android.conscrypt/cacerts"
  cd "$DATA_DIR" || exit 1
  nohup "$DATA_DIR/guludrive" >>"$DATA_DIR/guludrive.log" 2>&1 </dev/null &
  echo $! > "$DATA_DIR/guludrive.pid"
  sleep 1
  if ! is_running "$DATA_DIR/guludrive.pid"; then
    echo "GuluDrive 启动失败，日志:"
    tail -n 20 "$DATA_DIR/guludrive.log" 2>/dev/null
    rm -f "$DATA_DIR/guludrive.pid"
    exit 1
  fi
  echo "GuluDrive 已启动 (PID $(cat "$DATA_DIR/guludrive.pid"))"
fi

cat <<EOF

数据目录: $DATA_DIR
Web 管理: http://127.0.0.1:8787/
WebDAV:   http://127.0.0.1:8787/dav

首次使用：用手机浏览器打开上面的 Web 管理地址，初始化管理员，再在设置里添加 Google 账号。
WebDAV 登录：用 GuluDrive 的管理员用户名和密码（Basic Auth）。
大文件请保持默认 BMP 分段（150 MB），MP4 载体不支持拖动/续播。
EOF
