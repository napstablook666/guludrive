# GuluDrive Rust 与 WebDAV 第十二轮独立验收

**退回「修复服务或性能」。本轮没有可供切换的候选版本。** 两个启动入口都调用 Rust，但请求仍落在普通文件目录。已有的 SQLite 映射、密码和云端文件不会随入口切换而生效。请保持在用服务和数据目录不变。运行、性能与回退均待验。

## 本轮审阅了哪个版本

- 分支 `kettu/daiguludrive-rust-guludrive-webdav`，审阅提交 `9e335b21616efc53ccf64db0f0adb2c1d834712b`。`git diff --name-only 2704c6c 9e335b2` 只列出第十一轮报告。最近的存储提交为 `2704c6c804956f5c1126307d607dedbe0f4d8339`。Go 基准提交为 `73e9e9596ce1ffa3f2e3d1e6607a0fbb782289e9`，早于两端切换到 RunRust 的 `968c94f`。
- 独立核对了[验收指标](kettu://artifact/art_01M9S1W1N0PZW8DA13HC45Y48M)、[第十轮报告](kettu://artifact/art_01M9SSA6C9V2XF5YHGWC2Y7QF3)和仓库第十一轮记录。以提交中的入口、实际路由与调用方为判定依据。
- 审阅时另有未提交的 `rust/service/Cargo.toml`、`src/storage.rs` 修改，以及 `src/` 下未跟踪的 `auth.rs`、`error.rs`、`google.rs`、`model.rs`、`schema.sql`、`wire.rs`。草稿中已出现 `publish`、`recover`、账户及认证逻辑。新版 `storage.rs` 引用 `crate::error`、`crate::model` 和 `include_str!("schema.sql")`，仅提交已跟踪文件会漏掉依赖。审阅时 `main.rs` 与被审提交相同。这些草稿留给原作者继续集成。

## 影响使用的源码问题

| 优先级与归属 | 可复核的证据 | 修复后要观察的结果 |
|---|---|---|
| P0 服务与数据 | `rust/service/src/main.rs` 第 14、60、85、139、169 行。入口未声明 storage 或构造 Storage。PROPFIND 调 `fs::read_dir`，读取走本地 `File::open`，PUT 直接在目标目录写临时文件并 rename。 | 两个入口使用旧版兼容的实例锁和 SQLite 逻辑命名空间。只出现逻辑目录项。DAV、下载、预览读到相同的原文件字节。保留账户授权、代理和链接权限。 |
| P0 登录与前端 | `main.rs` 第 23、169 行有默认回环、非回环需环境密码及 Host、Origin 检查，认证只读环境 Bearer。路由没有 `/`、`/api/setup`、`/api/session`、`/api/files`、`/download`。对照 `app/service.go`、`app/api.go`、`web/src/api/client.ts` 和 `ui/api/setup.go`。 | 新装在 `127.0.0.1:8787` 网页、原生、API、DAV 直接可用。升级保留旧 bcrypt 密码、会话与 DAV Basic 兼容。主动设密、改密、非回环限制、正常浏览器来源和无 Origin 的原生及挂载客户端各有实测。 |
| P0 DAV 与写入 | `app/dav.go` 第 73 行的九种方法中，Rust 仅处理 PROPFIND、GET、HEAD、PUT。其余返回 405。非零 Depth 只列一层，根目录 href 拼接成 `/dav//`。PUT 有同步、改名及部分错误清理，未接条件提交、任务恢复和重启清理。 | 真实挂载识别 `/dav/`。补齐 OPTIONS、MKCOL、COPY、MOVE、DELETE、目录属性与深度。覆盖冲突、断流、异常退出及重试后核对原件、提交次数、临时目录和任务状态。 |
| P1 媒体与网页 | `internal/store/read.go` 按段及载体偏移取逻辑数据，`app/file_response.go` 按 `CarrierKind` 限制 MP4 载体。Rust 按本地扩展名推断类型并声明字节范围，`preview` 忽略 `disposition`。`FilesView.vue` 第 41–45 行通过新窗口打开文件。列表或链接请求的 abort 未覆盖这个窗口的媒体请求。 | 网页实测图片、限长文本、PDF、浏览器支持的音视频和下载。区分原始 MP4 视频与 MP4 存储载体。关闭后记录客户端、服务端和远端的停止时间及新增传输量。 |
| P1 桌面与分发 | `cmd/guludrive/main.go` 与 `ui/cmd/desktop/main.go` 调 `app/command/rust.go`。该文件查找外置服务，固定探测 8787，响应小于 500 即就绪。退出时 Kill，未等待上传排空。`ui/preview.go` 的 PreviewURL 只找到测试调用。 | 每个平台随包提供匹配的服务。隔离端口下 UI 与探测指向本次子进程，覆盖端口占用、提前退出、关闭排空和原生菜单打开选中文件的网页预览。 |

## Actions 与基准测试的独立复核

通过 `gh run list --repo <仓库> --commit <完整提交号> --json workflowName,status,conclusion,url,headSha` 查询 [fork](https://github.com/napstablook666/guludrive/actions) 和 [origin](https://github.com/nekohy/guludrive/actions)。两个仓库对 `9e335b2`、`2704c6c`、`73e9e95` 的六次查询均为 `[]`。工作树内也未找到可归属上述版本的成套产物或原始样本。没有运行链接或可用安装包。

**基线在干净检出时缺少嵌入资源。** `app/service.go` 和 `app/server_test.go` 导入 `internal/webui`。其 `assets.go` 第 11 行要求 `//go:embed all:dist`。对 `73e9e95` 和 `9e335b2` 分别执行 `git ls-tree -r --name-only <提交号> -- internal/webui`，均仅有两个 Go 文件。`.github/workflows/go-baseline.yml` 在 checkout 与 Go 测试之间没有生成或下载 `dist` 的步骤。按源码判断，干净 runner 会在编译 app 时缺少匹配资源。尚无 Actions 日志可确认具体报错。基线维护者应复用 `release.yml` 中取字体、构建 Web、传递 `internal/webui/dist` 的流程，并确保 benchmark 命令失败时经 `tee` 仍令任务失败。

`app/server_baseline_test.go` 使用内存 smokeFS。万项 PROPFIND 丢弃正文，只断言 207，未校验读取错误、完整 XML、唯一子项数。`coreEntry` 按路径长度赋 ID，等长样本共享 ID，且空载荷项也声明 2 MiB。随机读实际固定请求第一个文件的 `1048576–2097151` 并消费整个响应，只断言 206。应修正样本元数据、验证响应完整性、按可复现随机序列记录逐次首字节时间。Go 基线要使用确实运行 Go 服务的产物，当前无界面入口会启动 Rust。

`rust-service.yml` 仅配置 Ubuntu Rust 检查及单个服务产物。`rust/service/tests/smoke.py` 对 6 字节本地文件检查 PUT、206 内容、后缀、HEAD、越界 416、PROPFIND 和 API GET。该测试没有跨段、升级、恢复或真实客户端覆盖。`release.yml` 的 Web 加 `make matrix` 覆盖 Windows、Linux、macOS × amd64、arm64 × 原生、无界面共 12 个 Go 构建。需在同一集成提交的非发布 Actions 中配齐对应 Rust 服务并验证启动。

## 性能与真实客户端分开验收

下表均缺原始样本，差值和波动没有计算依据。运行链接待同一环境的对测任务生成。

| 受控指标 | Go 原始值 | Rust 原始值 | 差值与波动 | 验收标准 |
|---|---|---|---|---|
| 万项完整 PROPFIND P95，ms | 待测 | 待测 | 待测 | 每版每组至少 100 次，下降至少 30% |
| 随机 1 MiB 首字节 P95，ms | 待测 | 待测 | 待测 | 每版每组至少 100 次，下降至少 25% |
| 1 GiB 上传中位数，MiB/s，并发 1、4 | 待测 | 待测 | 待测 | 各至少 5 轮，未饱和提升至少 15% |
| 1 GiB 下载中位数，MiB/s，并发 1、4 | 待测 | 待测 | 待测 | 各至少 5 轮，未饱和提升至少 15% |
| 饱和吞吐与资源 | 待测 | 待测 | 待测 | 已达可用带宽 90% 时维持该水平，比较 CPU、峰值内存和临时空间 |

固定机器、网络、样本和客户端，冷、热缓存各自交替跑 Go 与 Rust。保留每次状态、字节数、耗时和运行顺序，报告绝对差、相对变化及波动。用至少 1 GiB 的 BMP 分段文件验证跨段随机读取。另取普通视频和 MP4 载体，记录请求 Range、状态、Content-Range、类型及原始内容对照。支持随机读时核对 206、越界 416 与拖动结果。其余验证顺播或下载。

**真实客户端待验。** 用对应平台的原生和无界面包分别启动，再用实际挂载客户端打开万项目录，核对非 ASCII 路径、复制、改名、覆盖、取消和重试。单独记录客户端版本、用户操作时间、结果及退出后残留。当前没有这些运行记录。

## 同一隔离副本回退演练待执行

1. 从一致备份准备隔离数据和测试云端对象，保留旧版产物。由旧 Go 单独打开副本，读回旧文件，登记路径、长度、实际内容、密码和权限验证结果。停写，退出并确认写入者已释放锁。
2. 只启动对应集成版本的 Rust 服务。先复核旧数据及密码，再新增中文路径文件、跨段文件并覆盖既有文件。逐项记录确认提交的内容和版本。中途取消另一笔覆盖，模拟异常退出后重启，检查原文件保留、无重复提交和临时残留。
3. 停止 Rust 写入，确认进程退出且锁释放。让旧 Go 打开**同一份写后副本**，逐项核对升级前未变文件、全部新增文件、成功覆盖后的内容与中断目标。任何遗漏均判定回退失败。恢复升级前快照会丢失本次需验证的增量。

优先退回服务步骤完成真实存储、认证和 API/DAV 接入。网页、桌面及基线分别补齐上述调用与测试。重新送验需提供集成提交号、非发布 Actions 运行链接、同版本成套产物与原始数据。远程推送修复分支、触发 Actions 需明确授权，真实挂载需可控客户端与隔离数据。仓库限制本机编译，本轮只完成静态审阅和运行证据核对。
