# GuluDrive Rust / WebDAV 第十轮独立复测与回退验收

## 结论：退回「修复服务或性能」；运行验收与回退演练待验

本轮复核当前分支最新集成 `a2c7838a8e8e4189ed3b1e1e044b703828e8e9aa`。相对上轮审阅的 `c7698b0b8320b89141ba561fe454eda8773a42d9`，唯一新增是第九轮验收报告 `docs/validation/rust-webdav-independent-review-round9.md`；相对产品候选 `13fd7389addb75f3e211099cc89bf0a7af97a4b3`，`app cmd core internal rust ui web worker .github` 下无产品、测试或工作流改动。工作区在本轮开始时干净，`git diff --check` 通过。

结论与上轮相同：目前仍没有可进入运行验收的兼容候选。Rust 服务仍只有本地文件树和简化 DAV/API，旧存储与认证契约、产品 API、写入恢复及媒体载体路径均未接通；两入口继续使用 RunRust 的既有薄包装。性能数据、Actions 构建产物、真实客户端、异常恢复和回退读回均没有新增证据。本轮未改产品实现、未启动服务、未做本机构建或客户端/数据副本操作。

## 被审对象及变更检查

- 分支：`kettu/daiguludrive-rust-guludrive-webdav`
- 当前 HEAD：`a2c7838a8e8e4189ed3b1e1e044b703828e8e9aa`
- 上轮检查的产品基准：`13fd7389addb75f3e211099cc89bf0a7af97a4b3`
- 本轮相对上轮 HEAD 的差异：只新增 `rust-webdav-independent-review-round9.md`
- 相对产品基准的核心目录差异：无

本轮重读 Rust 服务入口/处理器、RunRust 生命周期、Rust Actions、Go 基线 workflow 和上轮完整报告；确认前次记录的关键源码事实仍在当前版本。原始问题清单和完整复测方案见[第九轮独立复测与回退验收](kettu://artifact/art_01M9SHEC42GA40QFQX0X2T01XW)。该报告作为历史基线，本轮以下记录仅更新候选版本与本次查询结果。

## 当前实现复核

### 服务与数据兼容：阻塞

`rust/service/src/main.rs` 的 AppState 仍以 `root: Arc<PathBuf>`、环境变量密码、Host/Origin 配置组成。启动创建 `GULUDRIVE_DATA_DIR` 指定的普通本地目录。代码仍未接旧 SQLite settings/manifest、逻辑路径映射、云端对象及 BMP/MP4 carrier、账户授权/代理、已有 bcrypt 密码/会话、原下载链接语义或跨进程单写者锁。Go 原版的私有数据根和 `instance.lock` 不由 Rust 接管。

这使升级时旧逻辑数据及访问控制无法由该服务证明兼容；两个进程通过不同地址或入口仍可同时写相同目录。不能把“仅一份启动器注释要求 sole writer”当成锁或迁移保证。责任归属：**迁移 Rust 服务与 WebDAV**。

### 产品 API 与 DAV：阻塞

当前 Axum 路由仍只有 `/api`、`/api/status`、`/api/file`、`/dav`、`/dav/{*path}`。原生 setup 调用 `/api/setup`，Vue 依赖 `/api/files` 和 cookie 会话；文件列表、账户、目录及下载链接等完整旧 API 未由 Rust 实现。入口已经指向 Rust 服务，因而不是可并行保留 Go 服务而不影响既有路径的状态。

DAV handler 仍只实现 PROPFIND、GET、HEAD、PUT。OPTIONS/MKCOL/COPY/MOVE/DELETE、完整 Depth 与属性语义、条件写入和恢复路径缺失。PROPFIND 对任何非零 Depth 都按一级处理，根 href 可能为 `/dav//`，目录读取忽略 metadata 失败条目。上传临时文件置于目标目录；强制进程退出的残留扫描、可见性隔离和重启恢复没有证据。

流式 PUT、随机临时名、文件 sync 后 rename 应保留为已有实现进展，但正常错误清理不能代替进程崩溃/断电恢复证明。仍需对目录并发可见性、重复 PUT 幂等、覆盖冲突、中断保留原文件和重启后临时文件清理做运行验证。

### 媒体、读取与取消：待运行验证且能力不完整

文件响应继续按扩展名推断 MIME，并对所有普通文件声明支持 Range；没有依据逻辑文件 manifest 判断 MP4 存储载体的原格式与随机读能力。与 Go `mp4FileRequest` 对 MP4 carrier 禁用 Range 的语义不一致。If-Range 使用临时推导的 validator，却不提供相应 validator 响应头；`disposition` 查询参数没有被 preview handler 消费。没有受限长度文本预览或载体区分。

传输实现使用 64 KiB chunk 和有界 channel；消费者断开后 send 失败会结束读取。这证明代码中有背压/取消机制，不证明真实浏览器关闭预览后网络源端已经停止，也不证明上游取消传播、停止时延和总字节量。Vue AbortController 管列表或链接准备 fetch，不是新窗口媒体 GET 的取消控制。

普通视频内容与 MP4 存储载体必须分别验证；对可随机读数据记录跨段拖动、206、416、Content-Range 与响应内容；不支持随机读时验证顺播或下载降级。图片、受限纯文本、PDF 和浏览器支持的音视频均无本轮实际展示证据。

### 桌面启动和预览：仍未集成

`app/command/rust.go::RunRust` 仍启动外置 `guludrive-service`，默认 PATH 搜索，监听和数据目录默认值沿用环境变量/本地相对路径。就绪检查固定访问 `127.0.0.1:8787/api/status` 并接受任意小于 500 的响应；因此端口上旧服务可能被误认作新子进程。自定义监听地址下 UI URL 仍固定；子服务退出监测、优雅关闭、上传排空及旧 UI 主线程锁定约定没有补齐。

`ui/preview.go::PreviewURL` 仍只定义 helper 和测试，未发现桌面生产动作调用。Actions 没有为原矩阵十二个 Windows/Linux/macOS × amd64/arm64 产物配套 Rust sidecar 的证据。原生打开网页预览、无界面启动、端口冲突及真实 DAV 挂载均待验。责任归属：桌面与挂载步骤补齐生命周期、分发和客户端证据；网页预览步骤补齐 UI 交互和取消。

## 远程构建、测试和性能记录

本轮用 GitHub CLI 对当前 SHA 查询 fork `napstablook666/guludrive` 与 origin `nekohy/guludrive` 的 Actions，均返回空列表：

| SHA | Fork 运行 | Origin 运行 |
|---|---|---|
| `a2c7838a8e8e4189ed3b1e1e044b703828e8e9aa` | `[]` | `[]` |

没有本轮同 SHA 的成功 workflow 链接或可下载候选。Rust workflow 配置的是 Ubuntu fmt、cargo test、Clippy、release build、Python smoke 和单一 Rust binary artifact，触发路径限于 `rust/**` 及该 workflow 文件。它不覆盖 Go 原生/无界面入口、多平台组合和 Rust sidecar 一体化。Smoke 仅检查少量 PUT、Range、HEAD、PROPFIND 和普通文件 GET，不覆盖升级旧数据、完整 DAV、授权、载体、长传输、取消恢复、真实 UI 或回退。

Go baseline workflow 虽提供手动触发与 benchmark artifact 上传，当前没有运行记录。已有 `random-range-1m` 是固定文件、固定偏移并消费完整响应，不是逐请求随机 1 MiB 首字节 P95。它也不含确认要求的 1 GiB 上传/下载并发 1/4、冷/热 AB 交替及配套 CPU/内存/临时空间数据。不能用 benchmark 名称或 workflow 配置当实测结果。

| 指标 | Go | Rust | 差值/波动 | 门槛及本轮状态 |
|---|---|---|---|---|
| 10,000 项完整 PROPFIND，P95 | 待测 | 待测 | 待测 | 各 ≥100 次；下降 ≥30%；待验 |
| 随机读取 1 MiB 首字节，P95 | 待测 | 待测 | 待测 | 各 ≥100 次；下降 ≥25%；待验 |
| 1 GiB 上传并发 1 / 4，中位吞吐 | 待测 | 待测 | 待测 | 新旧各至少 5 轮；未饱和提升 ≥15%；待验 |
| 1 GiB 下载并发 1 / 4，中位吞吐 | 待测 | 待测 | 待测 | 新旧各至少 5 轮；未饱和提升 ≥15%；待验 |
| 达可用带宽 90% 时的吞吐及 CPU/内存/临时空间 | 待测 | 待测 | 待测 | 比较并记录；待验 |

统计仍应在同环境以固定数据和网络交替测新旧版本，冷缓存、热缓存分开；报告原始样本、单位、P95 算法、波动、runner 信息及 Actions 链接。受控测量与真实客户端体验分别提交。

## 运行与数据回退状态

本轮没有可运行同 SHA 候选，故未启动候选、浏览器、原生窗口或 WebDAV 客户端，也未对任何用户数据目录做写操作。以下验收项维持**待验**：

- 同 SHA 原有构建矩阵、无界面和原生启动、原生打开网页预览。
- 全新安装回环免登录、升级旧密码保留、显式启密，以及非回环强制设密和 Host/Origin 边界。
- 真实 WebDAV 挂载、万项目录完整性、复制、读写、取消、重试和异常恢复。
- 普通媒体文件和 MP4 存储载体的请求/响应内容、Range 能力、跨段拖动及下载/顺播降级。
- 上传中断或候选异常退出后原文件保留、无重复提交、临时数据恢复/清理。
- 同一隔离副本停写→候选迁移/读写→写入新建及覆盖→停止候选→旧版回退并读回所有新增和覆盖数据。

回退演练必须使用同一个隔离数据副本，记录旧/候选版本、停写状态、进程身份与互斥锁、升级前清单、候选期所有新增/覆盖项目及读回内容。恢复升级前快照不能替代旧版读回候选期新增数据。双服务不得同时写同一份数据。

## 重新送验的下一步

本轮退回 **「修复服务或性能」**，责任回到 **「迁移 Rust 服务与 WebDAV」**：先完成旧 SQLite/manifest/云端载体、账户授权与代理、已有密码/会话、单写者及原 API 兼容，并补全 DAV 条件写和异常恢复；提供真实兼容集成的产品变更。再由桌面和网页步骤完成 sidecar/生命周期/原生预览/预览取消接入。基线步骤提供按已确认指标生成的原始性能样本与 Actions 运行链接。

要重新进入运行验收，须提供同一集成 SHA 的 Actions 原矩阵结果、可运行 Rust 与桌面/无界面产物，并备齐隔离数据副本和客户端环境。推送修复分支、dispatch Actions 或下载候选均需既定授权；本轮没有执行这些远程操作。复审以产品修复增量和有效运行证据为基础，不以重复报告文档作为通过依据。验收通过仍不代表发布或替换用户运行环境。
