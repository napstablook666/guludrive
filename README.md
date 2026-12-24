# GuluDrive

根据 Google Photos 安卓端协议实现的网盘工具
提供独立的 Web 与 MyGo 原生界面

| 文件列表 | 设置 |
| --- | --- |
| ![文件列表](docs/screenshots/1.jpg) | ![设置](docs/screenshots/2.jpg) |

## 特性

- 模拟 Pixel XL 无限容量
- 支持伪装 BMP/MP4 来实现任意文件上传
- 使用 SQLite 来实现文件系统映射

## 启动

| 程序 | 界面 |
| --- | --- |
| `guludrive-平台-架构` | Web 服务与原生窗口 |
| `guludrive-no-ui-平台-架构` | 只有 Web 服务 |

默认 **http://127.0.0.1:8787/**，API 为 `/api`，WebDAV 为 `/dav`


## Android

已 root 的 Android arm64 手机可以直接运行 `guludrive-no-ui-linux-arm64`。release 工作流会额外打包 `guludrive-android-arm64-<版本>.zip`（内含 `dnsfix`、启动/停止脚本和说明），用 MT 管理器以 root 执行 `start.sh` 启动，手机浏览器管理、外部播放器走 WebDAV 播放。详见 [docs/android.md](docs/android.md)。

## 上传

小文件始终使用单个 BMP，大文件在设置中选择载体：

| 大文件方式 | 默认分段 | 可设范围 | 单个完整载体上限 |
| --- | --- | --- | --- |
| **BMP（默认）** | 150 MB | 100–150 MB | 150 MB |
| MP4 | 6 GB | 1–9 GB | 9 GB |

BMP 与 MP4 载体均支持 HTTP Range、断点续传和在线预览拖动。服务端内置磁盘分块缓存（`DataDir/cache`），重复读取与拖动进度条可直接命中本地缓存；Google 原始视频源忽略 Range 时，被跳过的前缀也会自动写入缓存，避免反复下载。WebDAV 支持 `LOCK`/`UNLOCK`、`If` 条件头、`PROPPATCH` 扩展属性与未知长度（`chunked`）PUT。

WebDAV `PUT` 会在完整请求体安全写入本地后返回，并在后台完成载体处理与 Google Photos 提交。响应中的 `Upload-Job` 可用于查询任务；任务发布前，文件还不会出现在目录或读取接口中。

AutoSync 和 Air Explorer 继续使用原来的 `/dav` 地址与标准 `PUT`。请求体接收完前断线时，标准 `PUT` 需从头重试；若完整请求已入队但响应丢失，任务仍会继续，同路径重发会在任务完成前冲突；`failed`/`conflict` 终态后可重试，`uncertain` 仍锁定路径并须先核查远端。普通客户端只有拿到 `Upload-Job` 才能查询对应任务；支持分块客户端可改用带持久化偏移的 `/api/uploads` 会话。接口、迁移和状态语义见 [docs/webdav-upload.md](docs/webdav-upload.md)。

## 下载

- **本地**：经 GuluDrive 转发下载流
- **GDirect**：改用验证过的 Google IP 转发
- **CF Proxy**：经 Cloudflare Worker 直连 Google，文件流不经本机

链接默认 15 分钟有效

## 构建

需要 Go **1.27.3**；构建 Web 资源另需 Node 22+。首次检出先取字体（MiSans 许可禁止单独分发字体，仓库只保留声明与许可原文）：

```sh
pwsh -File scripts/fetch-fonts.ps1     # Windows
sh scripts/fetch-fonts.sh              # Linux / macOS
```

```sh
make web                     # 构建内嵌 Web 资源（唯一需要 Node 的步骤）
make all                     # Web 资源 + 本机两版
make check                   # go vet / go test / Worker 测试

make linux-arm64             # 跨平台：仅 Go 构建，需先 make web
make windows-amd64 no-ui-windows-amd64
make matrix                  # 一次编译全部 12 个产物
```

产物位于 `dist/guludrive[-no-ui]-平台-架构[.exe]`，平台为 `windows linux darwin`，架构为 `amd64 arm64`

**推 `v*` 标签时 GitHub Actions 并发编译全部 12 个产物并发布 Release**

## 许可

字体为 **MiSans 4.009**（小米），未做修改，声明与许可原文见 `web/public/legal/`，运行时可从 `/legal/` 读取。MiSans 许可禁止改造字体或单独分发字体文件，因此字体文件不入库，请用上面脚本获取。

Vue、Vite、Lucide 及其余依赖各自遵循其许可。

## 参考

- 谷歌相册协议：[gotohp](https://github.com/xob0t/gotohp)、[gpmc](https://github.com/xob0t/gpmc)
- 谷歌优选：[gdirect](https://github.com/mizorewww/gdirect)
- 原生UI实现：[mygo](https://github.com/egoist/mygo)

## 鸣谢
- 开源宣传：[linux.do](https://linux.do)
