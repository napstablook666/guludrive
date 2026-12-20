GulUDrive Android arm64 便携包（@VERSION@）
==========================================

这个包让 GulUDrive 直接跑在手机上：数据仍然存进你的 Google 相册（伪装 Pixel XL），
手机本机用浏览器管理、用外部播放器通过 WebDAV 看视频，不需要电脑常开。

内容
----
guludrive           本仓库构建的 guludrive-no-ui-linux-arm64（Web + API + WebDAV，无原生窗口）
dnsfix              本地 DNS 转发器（源码见 dnsfix-src/）
start.sh            启动（需要 root）
stop.sh             停止
status.sh           查看运行状态
config.env.example  可选的 DNS 覆盖配置示例

前提
----
- Android arm64 手机，已 root（Magisk / KernelSU / APatch 均可）
- 能运行 root shell（MT 管理器里执行脚本时勾选 root，或用 su）

为什么需要 dnsfix
-----------------
官方二进制是 GOOS=linux、CGO_ENABLED=0 的纯 Go 静态程序。Android 没有 /etc/resolv.conf，
纯 Go 的 DNS 解析器找不到配置，会把查询发往 127.0.0.1:53 / [::1]:53，于是所有外网请求都失败
（典型报错：lookup ... on [::1]:53: connection refused）。
dnsfix 就监听在本机 53 端口，把 DNS 查询转发到 start.sh 自动探测出的系统 DNS
（getprop + dumpsys connectivity），并以公共 DNS 223.5.5.5 / 119.29.29.29 / 8.8.8.8 / 1.1.1.1 兜底。
同时 start.sh 会把 Android 系统 CA 证书合并成 ca-bundle.pem，通过 SSL_CERT_FILE 告诉 Go 去哪里找根证书，
否则 HTTPS 会报 unknown authority。

使用方法
--------
1. 把整个 zip 解压到手机任意位置（例如 /sdcard/Download/guludrive-android）。
2. 在 MT 管理器里进入该目录，长按 start.sh → 执行（勾选 root / 以 root 运行）。
   命令行等价写法：su -c "sh /sdcard/Download/guludrive-android/start.sh"
   脚本会把二进制安装到 /data/adb/guludrive（没有 /data/adb 时用 /data/local/tmp/guludrive），
   因为 /sdcard 通常不允许执行程序。
3. 手机浏览器打开 http://127.0.0.1:8787/ ，首次使用先初始化管理员，再登录。
4. 在设置里添加 Google 账号：点击连接 Google，会打开 accounts.google.com/EmbeddedSetup，
   登录后从 Cookie 里复制 oauth_token 的值粘贴回来（同意页停留也没关系）。
5. 外部播放器（VidHub / Infuse / nPlayer / VLC / Reex 等）添加 WebDAV：
   地址：http://127.0.0.1:8787/dav
   用户名 / 密码：就是第 3 步设置的管理员用户名和密码（Basic Auth）
6. 大文件保持默认 BMP 分段（150 MB），可以拖动进度、断点续传；不要切成 MP4 载体
   （MP4 载体不支持 Range，只能从头播）。

停止 / 状态
-----------
su -c "sh /sdcard/Download/guludrive-android/stop.sh"
su -c "sh /sdcard/Download/guludrive-android/status.sh"

数据与日志
----------
数据目录默认 /data/adb/guludrive（可用环境变量 GULU_HOME 覆盖）：
  store.db          SQLite 文件系统映射（不要删，删了相册里的文件就“找不到”了）
  temp/             上传临时文件
  instance.lock     单实例锁
  ca-bundle.pem     合并后的系统 CA 证书
  dnsfix.log        DNS 转发器日志
  guludrive.log     GulUDrive 日志

可选配置
--------
把 config.env.example 复制为 config.env（放在脚本目录或数据目录），可手动指定 DNS，例如：
  GULU_DNS="192.168.1.1 8.8.8.8"

注意
----
- 只监听 127.0.0.1，手机本机的浏览器和播放器可以访问；同一局域网的其他设备不能直连。
- 重启手机后需要重新执行 start.sh；可以用 MT 管理器或开机脚本自动执行。
- 手机网络切换（Wi-Fi ↔ 流量）后 DNS 上游可能变化，dnsfix 会按列表顺序自动重试；
  如果遇到解析问题，先执行 stop.sh 再执行 start.sh 刷新上游。
- 本包尚未在真机上验证，首次运行请看 status.sh 的日志确认 dnsfix 与 GulUDrive 都已启动。
