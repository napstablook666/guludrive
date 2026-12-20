#!/system/bin/sh
# GuluDrive Android 状态查看（需 root）

set -u

if [ -n "${GULU_HOME:-}" ]; then
  DATA_DIR="$GULU_HOME"
elif [ -d /data/adb ] && [ -w /data/adb ]; then
  DATA_DIR=/data/adb/guludrive
else
  DATA_DIR=/data/local/tmp/guludrive
fi

for n in dnsfix guludrive; do
  f="$DATA_DIR/$n.pid"
  if [ -f "$f" ] && p=$(cat "$f" 2>/dev/null) && [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
    echo "$n: 运行中 (PID $p)"
  else
    echo "$n: 未运行"
  fi
done

echo "--- dnsfix.log (最后 5 行) ---"
tail -n 5 "$DATA_DIR/dnsfix.log" 2>/dev/null
echo "--- guludrive.log (最后 5 行) ---"
tail -n 5 "$DATA_DIR/guludrive.log" 2>/dev/null

echo
echo "Web:    http://127.0.0.1:8787/"
echo "WebDAV: http://127.0.0.1:8787/dav"
