# GulUDrive Android 客户端

这是连接现有 GulUDrive 服务的原生 Android APK；它不是下方需要 root 的 Linux/arm64 服务 ZIP。客户端由 Kotlin、Compose、OkHttp 和 Media3 组成，APK 本身无需 root。服务根地址在登录界面配置；只持久化规范化地址，不保存管理员密码或会话 Cookie。首次连接会查询 setup 状态，必要时初始化管理员后登录。登录会话保存在进程内 CookieJar，切换服务或注销时清除。

## 云端构建与测试

`.github/workflows/android-apk.yml` 在 GitHub-hosted Ubuntu runner 上运行单元测试、Android lint、debug APK 构建，并启动一个 API 35 x86_64 模拟器运行仪器化启动检查。手动入口：仓库 GitHub 页面 → Actions → **Android APK validation** → **Run workflow**。成功时下载 `guludrive-android-debug-<commit>` artifact；测试报告保留 7 天。APK 使用 runner 自动生成的 debug 签名，适合验收安装，不是商店发布签名包。当前仪器化用例只验证应用启动和服务连接界面；真实服务登录、文件操作、鉴权媒体 Range/seek 仍需后续候选版本验收，不能据此声称已完成端到端播放。

客户端测试禁止在本机运行；所有 Gradle 构建、lint、单元测试和 Android 模拟器测试均由上述云端工作流执行。

## 客户端能力与播放说明

- 浏览根桶及目录、当前目录过滤/刷新、查看条目属性；通过现有接口新建桶/目录、上传文件、重命名、移动和带 ETag 的删除。
- 图片与严格 UTF-8 文本预览；图片输入上限为 32 MiB 并按最大边 2048 像素降采样，文本上限为 2 MiB。其他类型显示不支持的预览状态。
- 视频使用 Media3/Android 平台解码器与同一个 Cookie 会话访问 `/api/file`。服务响应 `Accept-Ranges: bytes` 时可拖动进度；`Accept-Ranges: none` 时显示顺序播放提示并禁用进度条拖动。MP4 carrier 当前不支持 Range，BMP carrier 可由服务端支持 Range；实际播放仍取决于容器、编码、设备解码器、网络与服务响应，不承诺所有文件兼容，也不转码。
- 播放位置按服务 host、canonical path 和 ETag 保存；后台时暂停并记录位置，退出播放页释放播放器。登录 Cookie 不进入 URL，OkHttp 自动重定向关闭。

连接地址允许 HTTPS，亦允许用户明确输入的 HTTP 局域网地址。由于该 APK 为支持此配置启用了 Android cleartext 请求，HTTP 会以明文传输；敏感登录优先使用 HTTPS。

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
5. 大文件保持默认 BMP 分段（150 MB），可拖动进度、断点续传；MP4 载体不支持 Range，长片播放不要切到 MP4。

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
