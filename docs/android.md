# Android arm64 便携包

把 GulUDrive 直接跑在已 root 的 Android arm64 手机上：服务只监听 `127.0.0.1:8787`，通过手机浏览器管理文件，用外部播放器走 WebDAV 看视频，不需要电脑常开。数据仍然存在 Google 相册里，所以这台手机只负责运行服务。

## 包里有什么

| 文件 | 作用 |
| --- | --- |
| `guludrive` | 本仓库 `make matrix` 产出的 `guludrive-no-ui-linux-arm64` |
| `dnsfix` | 监听 `127.0.0.1:53` / `[::1]:53` 的 DNS 转发器，源码在 `android/dnsfix/` |
| `start.sh` / `stop.sh` / `status.sh` | root 启动、停止、查看状态 |
| `config.env.example` | 可选的 DNS 覆盖配置 |
| `README.txt` | 给手机端用户看的完整操作说明 |
| `dnsfix-src/` | `dnsfix` 源码副本，方便审计 |

## 为什么需要 dnsfix 和 CA 合并

`guludrive-no-ui-linux-arm64` 是 `GOOS=linux`、`CGO_ENABLED=0` 的纯 Go 静态二进制。Android 没有 `/etc/resolv.conf`，Go 的纯 Go 解析器会退回查询本机 `127.0.0.1:53`，于是外网请求全部失败（典型报错 `lookup ... on [::1]:53: connection refused`）。`dnsfix` 占住本机 53 端口，把查询转发给 `start.sh` 从 `getprop` 和 `dumpsys connectivity` 探测到的系统 DNS；全部失败时再用公共 DNS 兜底。

纯 Go 二进制也读不到 Android 的系统证书目录。`start.sh` 把 `/apex/com.android.conscrypt/cacerts`、`/system/etc/security/cacerts`、`/data/misc/keychain/certs-added` 合并成 `ca-bundle.pem`，通过 `SSL_CERT_FILE` 传给进程。

## 使用

1. 从 GitHub Release 下载 `guludrive-android-arm64-<版本>.zip`，解压到手机任意目录（如 `/sdcard/Download/guludrive-android`）。
2. 在 MT 管理器里长按 `start.sh` → 执行（勾选 root），或 `su -c "sh /sdcard/Download/guludrive-android/start.sh"`。脚本会把二进制复制到 `/data/adb/guludrive`，没有 `/data/adb` 时用 `/data/local/tmp/guludrive`；`/sdcard` 通常不允许执行程序。
3. 手机浏览器打开 `http://127.0.0.1:8787/`，初始化管理员并登录；在设置里连接 Google 账号。
4. 外部播放器（VidHub / Infuse / nPlayer / VLC / Reex 等）添加 WebDAV：`http://127.0.0.1:8787/dav`，用户名和密码用 GulUDrive 管理员凭据（Basic Auth）。
5. BMP（默认 150 MB 分段）和 MP4 载体均支持 Range、拖动进度与断点续传；服务端磁盘分块缓存会缓存已读块，在线播放重复拖动更流畅。WebDAV 同时支持 `LOCK`/`If` 与 `PROPPATCH` 扩展属性，兼容 AutoSync、挂载盘和外部播放器。

停止与状态：

```sh
su -c "sh /sdcard/Download/guludrive-android/stop.sh"
su -c "sh /sdcard/Download/guludrive-android/status.sh"
```

数据目录默认 `/data/adb/guludrive`（可用 `GULU_HOME` 覆盖），其中 `store.db` 是 SQLite 文件系统映射，请保留。`config.env`（放在脚本目录或数据目录）可写 `GULU_DNS="192.168.1.1 8.8.8.8"` 手动覆盖 DNS 上游。

## 构建

构建全部在 GitHub Actions 的 `release` 工作流里完成，不在本地编译：

- `frontend` 任务构建内嵌 Web 资源；
- `backend` 任务的 `make matrix` 已经产出 `dist/guludrive-no-ui-linux-arm64`；
- 随后用 `GOOS=linux GOARCH=arm64 CGO_ENABLED=0` 构建 `android/dnsfix`，再由 `android/package.py` 把二进制、脚本、README 和源码打进 `dist/guludrive-android-arm64-<版本>.zip`；
- 该 zip 与 `SHA256SUMS` 一起上传为 artifact；打 `v*` tag 时自动挂到 GitHub Release。
