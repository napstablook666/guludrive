#!/system/bin/sh
# GuluDrive Android 停止脚本（需 root）

set -u

if [ -n "${GULU_HOME:-}" ]; then
  DATA_DIR="$GULU_HOME"
elif [ -d /data/adb ] && [ -w /data/adb ]; then
  DATA_DIR=/data/adb/guludrive
else
  DATA_DIR=/data/local/tmp/guludrive
fi

for n in guludrive dnsfix; do
  f="$DATA_DIR/$n.pid"
  [ -f "$f" ] || continue
  p=$(cat "$f" 2>/dev/null)
  exe=""
  [ -n "$p" ] && exe=$(readlink "/proc/$p/exe" 2>/dev/null)
  case "$exe" in
    */"$n"|*/"$n (deleted)") ;;
    *) exe="" ;;
  esac
  if [ -n "$p" ] && [ -n "$exe" ] && kill -0 "$p" 2>/dev/null; then
    kill "$p" 2>/dev/null
    i=0
    while kill -0 "$p" 2>/dev/null && [ "$i" -lt 25 ]; do
      sleep 0.2
      i=$((i + 1))
    done
    kill -0 "$p" 2>/dev/null && kill -9 "$p" 2>/dev/null
    echo "$n 已停止 (PID $p)"
  else
    echo "$n 未在运行"
  fi
  rm -f "$f"
done
