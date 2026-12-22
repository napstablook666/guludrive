# GulUDrive Android 客户端：接口与验收合同

状态：接口核对稿，供下一步界面设计与实现复用。依据当前 `app/`、`core/`、`ui/api/` 和 `web/src/` 实现；本文件不把 Android arm64 ZIP 当作 APK。

## 1. 产品边界

Android APK 是连接现有 GulUDrive HTTP 服务的原生客户端，不内嵌 Go 服务，不新增云端转码，也不改变现有 root Linux/arm64 ZIP 的部署入口。服务地址由用户输入并持久化；APK 首版交付 debug APK。

首版聚焦：

- 登录会话与服务地址管理。
- 桶/目录导航、面包屑返回、刷新和加载/错误状态。
- 文件和目录的元数据查看。
- 新建桶/目录、上传（若设计阶段保留）、重命名、移动、删除；写操作使用 ETag 条件，冲突后刷新确认。
- 图片预览、UTF-8 文本预览；未知类型显示下载/打开外部应用入口。
- 带会话鉴权的原生视频播放：播放/暂停、进度拖动、全屏、横竖屏切换、播放位置恢复、网络/格式/鉴权错误反馈。

## 2. HTTP 会话与请求规则

服务端 API 使用 cookie-only 的内存会话：

- `POST /api/setup`：首次初始化，body `{username, password}`；仅在未初始化时使用。
- `GET /api/setup`：读取 `{initialized}`。
- `POST /api/session`：登录，body `{username, password}`；成功返回 `{ok:true}` 并设置 `guludrive_session_<data-dir-hash>` cookie。
- `DELETE /api/session`：注销，返回 `{ok:true}`。
- 后续 API 必须携带同一 cookie；服务端重启会使内存会话失效，客户端收到 401 时清理本地会话并回到登录页。
- 非 `GET`/`HEAD` 请求必须发送 `X-GuluDrive-Request: 1`。原生客户端可省略 `Origin`；不得发送 `Sec-Fetch-Site: cross-site`。HTTPS 服务使用 Secure cookie。
- API 错误是安全的 JSON 错误对象；客户端不展示原始响应体、凭据、上游 URL 或 provider 信息。至少区分 401、403、404、409/412、413、416、429、502/503。

服务地址需要接受 `http://` 或 `https://`，保存前规范化并拒绝带用户信息、query、fragment 的地址。生产使用 HTTPS；HTTP 只作为用户明确配置的本地/局域网服务入口。

## 3. 文件与目录接口

所有 `path` 都是 canonical absolute path，通过 query 参数编码一次：`/api/files?path=%2Fbucket%2Fdir%2Ffile`。

| 能力 | 请求 | 成功响应 | 客户端语义 |
| --- | --- | --- | --- |
| 列桶 | `GET /api/buckets` | `{buckets: Bucket[]}` | 根目录展示桶 |
| 新建桶 | `POST /api/buckets`，`{name}` | 201 `{entry}` | 仅根目录 |
| 新建目录 | `POST /api/directories`，`{path}` | 201 `{entry}` | 当前目录下创建 |
| 列目录/查条目 | `GET /api/files?path=...` | `Listing {entry, entries[]}` | `entry` 是当前目录或文件；目录返回直接子项 |
| 上传/替换 | `PUT /api/files?path=...`，body 为文件 bytes | 201 `{entry}` | 发送 `Content-Type`；新建用 `If-None-Match: *`，替换用 `If-Match: "id-version"` |
| 删除 | `DELETE /api/files?path=...` | 200 `{ok:true}` | 必须带 `If-Match`；目录删除为递归删除，UI 必须明确提示不可撤销 |
| 移动 | `POST /api/move`，`{source,destination,overwrite,recursive}` | 200 `{entry}` | `If-Match` 约束源条目 |
| 复制 | `POST /api/copy`，同上 | 200 `{entry}` | 首版可隐藏，若做批量管理则复用 |
| 文件内容 | `GET/HEAD /api/file?path=...` | bytes + headers | 图片、文本、视频统一内容读取入口 |

当前服务没有独立 rename endpoint。重命名是同目录 `POST /api/move`，`destination = parent(source.path) + newName`；APK 应复用该合同，不自行增加 rename API。

`Entry` 字段：`id`, `path`, `name`, `isDir`, `size`, `modTime`, `version`, `contentType`, `bucket`。ETag 为带引号的 `"id-version"`。列表刷新后必须以新 ETag 为准，避免陈旧条目覆盖更新。

## 4. 预览与在线播放合同

### 4.1 通用响应

`GET /api/file` 和 `/dav/...` 都返回逻辑文件，不返回 BMP/MP4 载体的内部包装。响应包含 `Content-Type`、`ETag`、`Content-Disposition: attachment`；`HEAD` 可先取得大小和类型。客户端用 `Entry.contentType`/HEAD 的 MIME 选择预览器，不依据载体内部格式猜测逻辑文件类型。

推荐视频请求：

1. 先 `HEAD /api/file?path=...`，确认非目录、MIME、长度和可访问性。
2. 以同一 cookie 发起 `GET /api/file?path=...`，允许 Media3 的 `Range: bytes=start-end`、`If-Range` 和多次并发读取。
3. 收到 `206` 时校验 `Content-Range` 与总长度；`200` 也可播放但要记录为非 Range 路径。
4. 401/403 回到登录或显示会话失效；416 重新探测长度并清除超出范围的恢复位置；5xx 显示可重试错误，但不自动重复有副作用的写操作。

### 4.2 BMP 与 MP4 载体

- BMP 分段是首选视频上传载体：当前逻辑文件保持可 seek，服务端 `ServeContent` 支持标准单段/多段 Range，适合 Media3 拖动进度和恢复播放。
- MP4 载体不是“视频文件 MIME”的同义词，而是上传存储载体。当前服务对 `CarrierKind == "mp4"` 强制忽略 Range，返回 `200`、`Accept-Ranges: none`；长视频拖动和并发 seek 不应承诺可用。设置界面已有 MP4 警告，Android 首版必须说明此限制。
- APK 不解析或拼接私有载体，也不实现转码。若用户需要可靠在线播放，服务端上传设置选择 BMP；MP4 仅按顺序流式播放，设备/网络允许时才可用。
- 逻辑 MIME 与 BMP 载体分离：`Entry.ContentType` 是播放选择依据，`CarrierKind` 当前不序列化到 API JSON，不能让 Android 依赖该私有字段。

### 4.3 鉴权与播放器实现约束

Media3 `DataSource` 必须复用登录 cookie 的 HTTP 客户端，不能把管理员密码、session token 或 Google token 放进 URL。每次视频请求都应携带 cookie；不要使用未鉴权的 `/dav` 作为播放器后门。`/api/file` 的 attachment disposition 不影响 Media3 读取 MIME，但客户端要用 `Content-Type` 做轨道类型判断。

播放位置按服务地址 + canonical path + ETag 保存；条目版本变化时丢弃旧位置。旋转/全屏只改变 UI 容器，不重建播放器；退出页面释放播放器并保留位置。首次首帧、缓冲、拖动、完成和错误都要有明确状态。

## 5. 服务端必要修复与确认项

实现 APK 前需要在服务端/CI 侧确认以下合同；当前源码已提供大部分能力，但没有 Android 专用客户端测试证据：

1. 增加 API 合同测试覆盖 `cookie + X-GuluDrive-Request`、401 会话失效、目录列举、move rename、delete ETag 冲突、HEAD、BMP Range、MP4 `Accept-Ranges: none`。
2. 用真实或固定夹具验证 `GET /api/file` 的视频 MIME、首段 `206`、seek 后第二段 `206`、并发 Range 读取和远端读取失败时的安全错误响应。
3. 明确服务部署时的 HTTPS/反向代理 Host 与 `publicOrigin` 配置；Android 直连时不依赖浏览器 Origin。
4. 若 Media3 在目标设备上拒绝 `Content-Disposition: attachment` 或服务端返回的 MIME，需要先以云端仪器测试证据决定最小服务端调整；不在 APK 内做 MIME 欺骗或转码。
5. 保持 `/dav`、root Linux/arm64 ZIP 脚本和既有 Web 前端合同不变。ZIP 的 ABI/文件检查只证明便携包内容，不证明 APK 可安装、播放或 seek。

## 6. 可验收范围与测试边界

### 必须验收

- 单版本 GitHub-hosted Runner 云端构建 debug APK、lint、单元测试和仪器化测试；同候选版本产出 artifact。
- 在云端单版本 Android 模拟器安装 APK，配置服务地址，登录/注销并验证会话失效恢复。
- 从根目录进入桶和多级目录，刷新、返回、查看文件信息；重命名、移动、删除各验证成功与 ETag 冲突。
- 图片打开、文本打开、未知类型错误/外部打开提示。
- 对鉴权视频验证首帧、暂停/继续、至少一次 seek、旋转/全屏、退出再进度恢复；记录 BMP Range 与 MP4 顺序流行为。
- 检查实际截图或视频，确认加载、空目录、错误、播放缓冲和 seek 反馈可见。

### 明确排除

- 本机 Android SDK、模拟器、Gradle、编译、测试和安装；所有上述操作仅走 GitHub-hosted Runner。
- root 服务在 APK 内运行、Android 本地 WebDAV 服务、云端转码、离线媒体解密/破解、真实发布签名和商店上传。
- 不把 ZIP artifact、源码静态检查或 Web 前端测试计作 APK 安装/播放器证据。
