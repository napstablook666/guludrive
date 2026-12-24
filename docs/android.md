# GulUDrive Android 客户端

这是连接现有 GulUDrive 服务的原生 Android APK；它不是下方需要 root 的 Linux/arm64 服务 ZIP。客户端由 Kotlin、Compose、OkHttp 和 Media3 组成，APK 本身无需 root。服务根地址在登录界面配置；只持久化规范化地址，不保存管理员密码或会话 Cookie。首次连接会查询 setup 状态，必要时初始化管理员后登录。登录会话保存在进程内 CookieJar，切换服务或注销时清除。

## 云端构建与测试

`.github/workflows/android-apk.yml` 配置 GitHub-hosted Ubuntu runner：JVM 单元测试、Android lint、debug APK/仪器测试 APK 构建，以及一个 API 35 x86_64 模拟器。手动入口：仓库 GitHub 页面 → Actions → **Android APK validation** → **Run workflow**。真实服务验收需在同一次 dispatch 同时启用 `run_live_service_contract` 与 `run_live_service_ui`。APK 使用 runner 自动生成的 debug 签名，适合验收安装，不是商店发布签名包。

仪器测试会安装同候选 APK，并使用仅在 runner 生成的 90 秒 H.264/AAC MP4 与受控 MockWebServer API。用例包含配置 base path 服务地址、Cookie 登录、目录导航、文本/图片预览、预览页重命名/嵌套目录移动/取消删除/ETag 冲突、真实 Media3 首帧回调、65 秒 seek 的鉴权 Range/If-Range/206、全屏旋转与 Back、进度恢复与 ETag 失效、顺序播放禁用 seek/恢复、后台延迟 HEAD 竞态、媒体与管理 401、错误提示及重试。每个用例在交互中和结束/失败时采集实际模拟器截图及脱敏 HTTP trace；采集脚本在模拟器退出前保存安装信息、logcat 和媒体解码器信息。

seek 和恢复用例还会保存 `*-rendered-ready.json`：同时断言 Media3 READY、正在播放、当前位置与已解码视频帧时间戳均位于目标时间，并在随后至少推进 1 秒，避免仅凭进度文本变化或 seek 前首帧判定成功。截图断言会等待图片 fixture 的洋红色像素实际出现，并在横屏播放器区域采样画面颜色；播放器使用通过 XML `surface_type="texture_view"` 配置的 Media3 `PlayerView`，以便全屏视频与 Compose 控件正确叠放。另有已加载文本/图片的下载失败、管理 403，以及重试时 ETag 改变不复用旧位置的回归用例。上述检查需随每个候选在云端执行。
标准 APK job 还会在同一 GitHub-hosted Runner 启动仓库生产 Go HTTP handler，使用临时内存文件系统和 runner 生成的 MP4，随后让模拟器通过 `10.0.2.2` 访问它。`LiveServicePlaybackTest` 在该服务上实际完成登录、BMP 语义 Range 播放/seek、MP4 顺序播放及截图；服务端逐请求记录脱敏的 Range/If-Range/状态 trace。它验证的是生产 HTTP handler + APK/Media3 的云端联调，不接触 Google Photos 或用户数据。


### 可选的真实服务契约检查

手动触发 **Android APK validation** 时，可将 `run_live_service_contract` 设为 `true`，并填写 BMP 与 MP4 载体的规范路径。该 job 读取仓库 Secrets `GULUDRIVE_SERVICE_URL`、`GULUDRIVE_TEST_USERNAME`、`GULUDRIVE_TEST_PASSWORD`；Secrets 不写入 URL、日志或结果 JSON。服务地址必须是无账号、密码、查询参数和片段的 HTTP(S) 地址。

检查脚本 `.github/scripts/guludrive-live-contract.mjs` 只做只读媒体/会话合同检查：Cookie 登录、`/api/status`、根桶列表、BMP 的鉴权 `HEAD` 与两个 `Range`/`If-Range`/`206` 响应、MP4 carrier 的顺序 `200`/`Accept-Ranges: none` 响应，最后注销。结果保存在 `live-service-results/live-service-contract.json` 并上传为短期 artifact。它不会创建、移动、删除或上传文件，也不替代模拟器 UI 测试。

运行需要一个已初始化、可从 GitHub-hosted Runner 访问的测试服务账号，以及已存在且不含用户私密数据的 BMP/MP4 载体文件；由服务维护者提供路径和恢复条件。未提供 Secrets、路径或网络可达性时该检查保持未执行，不能把 MockWebServer 结果或脚本源码当作真实服务验收。

真实服务验收使用独立的 `live-ui` job，不复用 APK job 的本地 fixture：在同一次手动 dispatch 中同时启用 `run_live_service_contract` 与 `run_live_service_ui`，填写 BMP/MP4 路径，并由 Secrets 注入五项服务/账号值。该 job 等待合同检查和标准 APK job 成功，再在 API 35 模拟器上仅运行 `LiveServicePlaybackTest`；它不启动本地服务、不改写服务参数。结果 artifact `guludrive-android-live-ui-<commit>` 包含 candidate SHA、JUnit/Gradle 报告、BMP/MP4 截图、播放位置与渲染帧推进 JSON、脱敏 OkHttp HTTP trace（无 Cookie、凭据或 URL 查询）、logcat、安装信息和媒体解码 metrics；服务合同 artifact 单独记录实际 HEAD/Range/If-Range/状态结果。合同 job 的 JSON 与 live-ui 证据必须来自同一 run、同一提交并逐项审阅；任一 job skipped 都不算通过。
**这些是待运行的检查，不是已通过的验收结果。** 复核一次运行时，确认 run 的提交与 `candidate.json` 一致，并逐项查看报告、截图和 HTTP trace；fixture 截图须结合颜色采样断言与实际图片检查；live-ui 截图须确认 BMP seek 后画面和 MP4 顺序播放帧确实推进、控件布局可读：

- `guludrive-android-debug-<commit>`：真正的 `app-debug.apk`。
- `guludrive-android-test-reports-<run_id>`：lint/测试报告、`cloud-evidence/` 交互截图和 HTTP trace、`execution.json`、安装信息及 `media-fixture.json`。
- 两类 artifact 均保留 7 天。任务完成前须记录 run URL 与 APK artifact 链接，并实际查看关键截图；仅有工作流源码不代表安装、解码或交互成功。

## Release APK（`v*` 标签）

`release` 工作流在 GitHub-hosted Ubuntu runner 上执行 `gradle --no-daemon -p android assembleRelease`，并把 release 变体复制为 `guludrive-android-<标签>.apk`。它与 arm64 ZIP 一起写入同一份 `SHA256SUMS`，同时：

- 上传为 `guludrive-android-release-<commit>` artifact，保留 7 天；
- 挂到对应的 GitHub Release，下载入口是仓库 **Releases** 页面中的版本标签；
- APK 是未配置仓库签名密钥的 release 构建（文件本身未签名），适合审阅和交接；需要安装或商店分发时，须在发布方签名流程中重新签名。它与上面的 debug 验收 APK 是两类产物，不要混用。

从 Release 下载 APK 和同一 Release 的 `SHA256SUMS` 后，在同一目录执行 `sha256sum -c SHA256SUMS`，确认 APK 文件名与校验和条目一致。

受控夹具验证 APK 与播放器，不替代真实 GulUDrive/Google Photos 后端、真实 BMP 分段/MP4 carrier、物理手机解码器、系统文件选择器上传或外部查看器交接的端到端验收。用例未执行或某项未覆盖时，应随交付记录保留该限制。

客户端测试禁止在本机运行；所有 Gradle 构建、lint、单元测试和 Android 模拟器测试均由上述云端工作流执行。

## 客户端能力与播放说明

- 浏览根桶及目录、当前目录过滤/排序/刷新、查看条目属性；通过现有接口新建桶/目录、上传文件、重命名、移动和带真实 ETag 的删除。根桶条目的 ETag 来自 `/api/files` 的实际目录 Entry。
- 图片与严格 UTF-8 文本预览；图片输入上限为 32 MiB 并按最大边 2048 像素降采样，文本上限为 2 MiB。其他类型可下载到应用缓存并以受控 FileProvider URI 打开；下载上限为 128 MiB，不分享服务凭据。
- 视频通过 Media3、同一 OkHttp Cookie 会话访问 `/api/file`。探测阶段用 `Range: bytes=0-0` 与 `If-Range: <ETag>`，只有真实 `206` 且 `Content-Range` 匹配才启用 seek 和恢复位置。MP4 carrier 的服务端合同为 `Accept-Ranges: none`，因此按顺序播放；BMP carrier 可支持 Range。实际容器/编码播放仍取决于 Media3 与设备解码器，不转码、不承诺所有格式兼容。
- 播放位置键使用规范化完整服务地址（含 scheme、端口和 base path）、canonical path 与当前 ETag；恢复前重新 HEAD，失效位置不复用。后台暂停并保存位置，回到前台后提示用户重试继续播放；Activity 销毁时只取消任务并释放播放器，不在 Compose 清理期间改写界面状态；重试会重新读取 ETag，同版本 Range 媒体从保存位置恢复，版本改变从头播放；旋转保留播放器实例与当前位置；全屏 Back 先退出全屏。
- HTTP 401 清理该服务 Cookie 并返回登录；403、404/416、5xx/网络错误分别显示权限、条目/范围或可重试反馈。自动重定向关闭，媒体和 API 请求共用 CookieJar。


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
