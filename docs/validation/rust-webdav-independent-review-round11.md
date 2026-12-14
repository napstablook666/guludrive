# GuluDrive Rust / WebDAV 第十一轮独立复测与回退验收

## 结论：新增存储基础尚未接入，退回「修复服务或性能」

本轮被审集成为 `2704c6c804956f5c1126307d607dedbe0f4d8339`。与第十轮不同，本轮有实际产品源码增量：新增 `rust/service/src/storage.rs` 375 行，并在 Cargo.toml 增加 16 行依赖。但该模块没有被 Rust 二进制声明或调用，实际 HTTP/WebDAV、下载和预览仍操作普通本地文件树。新模块既未成为运行路径，也未进入现有 cargo test 的模块树。

**候选验收未通过；退回「迁移 Rust 服务与 WebDAV」完成实际接入及兼容迁移。** 当前 SHA 在两个远端均未查询到 Actions 运行，8787 无监听，也没有可复测候选产物。性能、真实客户端、密码升级、媒体传输、异常恢复和同副本回退后新增数据读回全部待验。本轮完成源码独立复核和验证条件检查，没有运行产品或数据回退演练。

## 1. 版本、增量与证据

| 项目 | 本轮结果 |
|---|---|
| 工作区 | `D:/AI/guludrive-worktrees/kettu-daiguludrive-rust-1181e7d7` |
| 分支 | `kettu/daiguludrive-rust-guludrive-webdav` |
| 被审 HEAD | `2704c6c804956f5c1126307d607dedbe0f4d8339` |
| 新提交 | `2704c6c feat: add SQLite storage compatibility groundwork` |
| 相对上轮提交 `6ca6e68` | Cargo.toml 增加依赖；新增 storage.rs；共 391 行 |
| 相对产品基准 `13fd738` | 核心目录内也只有上述两个文件变化 |
| 工作区及文本检查 | 审查开始时干净；`git diff --check` 通过 |
| 本机条件 | TCP 8787 查询返回 `NO_LISTENER_8787` |

本轮完整阅读新增存储文件、Cargo.toml、服务 main.rs、RunRust、旧数据库 schema、旧 manifest 与读取契约、Rust Actions。结构索引未建立，使用文件阅读与搜索核对调用关系。未修改前序产品代码。

历史范围、缺口和回退方案参考[第十轮独立验收报告](kettu://artifact/art_01M9SSA6C9V2XF5YHGWC2Y7QF3)与[第九轮报告](kettu://artifact/art_01M9SHEC42GA40QFQX0X2T01XW)。历史运行缺口保持待验，本轮没有将源码推断当作运行结果。

## 2. 新模块已有进展，但不是完成的存储迁移

### 已新增的基础

`storage.rs` 实现了以下静态基础，后续应保留并接入：

- `Storage::open`：校验目录、canonicalize，尝试持有 `instance.lock` 的排他锁；打开 `store.db`，设置 busy timeout、foreign keys、WAL 和 FULL synchronous。
- 空 schema v0 初始化：包含 objects、entries、buckets、jobs、accounts、settings，设置 user_version=3；字段主体与旧 `internal/database/database.go` 的 schema 对齐。
- 已有 schema v3：检查部分必要表存在；不修改既有逻辑条目。
- `lookup`、`list`：按 entries 表查找逻辑路径和目录项；保留 ID、大小、版本、contentType 和时间字段。
- `validate_read`：检查对象 live 状态、manifest、逻辑大小及 bucket account。
- 目录/数据库/锁文件/temp 的部分路径类型约束，以及 Unix 私有权限设置。

这些是存储兼容的准备代码，不是已验证的升级。没有 Actions 编译记录或旧副本读回证据；也没有实际读取远端内容、跨段流式读取、写入提交、恢复或旧版回退读回实现。

### P0：未声明、未构造、未调用

`Cargo.toml` 唯一 binary 入口仍是 `src/main.rs`。该文件没有 `mod storage`、没有 Storage 类型导入或 `Storage::open`，AppState 仍持有 `root: Arc<PathBuf>`。入口创建普通目录并注册原先五个简化路由。DAV PROPFIND 使用 `fs::read_dir`；GET/HEAD 与 preview 使用本地文件 metadata/open；PUT 使用目标目录临时文件和 rename。

因此新增排他锁、SQLite、manifest 检查完全不影响实际请求。若将旧私有目录指给当前服务，数据库和临时文件仍会被当作普通文件树访问，而不是逻辑文件内容。已有密码仍只看 `GULUDRIVE_PASSWORD` Bearer，没有从 SQLite settings 读取旧 verifier/会话。

静态复核入口：

```text
rg -n 'mod storage|Storage::open|storage::' rust/service
rg -n 'struct AppState|read_dir|File::open|fs::rename|route\(' rust/service/src/main.rs
```

前一类引用在本轮搜索中不存在；后一类本地处理器仍在。修复须把模块接到启动、鉴权、目录、DAV、下载及预览的同一套逻辑读写路径，不能只增加模块文件或依赖。

### P1：接入之前还需处理的新模块问题

1. **读取合法性与旧契约不一致。** 旧 `internal/store/read.go::readBounds` 调用 `validateManifest(..., true)`，要求已确认的完整对象；新 `validate_read` 调用的 validator 接受 queued/packing/sealed/uploading/uncertain，只要 remote/carrier 字段齐备。它也未对旧 validRemote 的引用格式和 carrier/remote SHA1 一致性做同等检查。已有真实 manifest 与异常状态样本应按旧读契约验证，避免给未确认内容发放读取能力。
2. **目录实现仍是逐项查询。** `list` 先取所有子 ID，再对每项分别调用 read_name 和 read_node，约增加 2N 次 SQL 查询，并在整个过程持有同一个 Connection mutex。万项目录存在约两万次逐项查询及阻塞其他调用的静态风险；这是待测风险，不是性能下降的实测结论。应采用完整条目集合查询并验证并发下清单一致性。
3. **schema/recovery 覆盖不完整。** v3 只检查五个表名，没有检查 jobs、必要列/根记录或恢复未完成提交。创建 schema 与能恢复旧 pending jobs 是两件事；单写者验证也必须测试 Go/Rust 互斥，而不是只测试两个 Rust 实例。
4. **没有网络或提交契约。** 模块尚无 account/settings 的消费接口、远端 backend、授权/代理续用、逻辑对象 pin/取消、载体按需读及写入恢复。依赖中加入 reqwest/bcrypt/sha 等不等于这些功能实现。

以上问题由服务步骤统一修复。新增模块尚未进入编译模块树，现有 smoke 即使通过也不会证明该文件的编译、行为或兼容性。

## 3. 未变化的产品运行缺口

| 范围 | 当前源码事实 | 修复归属 |
|---|---|---|
| 网页/API | Router 仍缺静态网页、setup/session、文件列表、账户/目录操作和既有下载链接 API；Vue `/api/files`、原生 `/api/setup` 缺后端闭环 | 服务 |
| 默认免登录与升级 | 回环默认无环境密码；非回环要求环境密码；旧 SQLite bcrypt/会话/Basic DAV 未接入 | 服务 |
| DAV | 仍只有 PROPFIND、GET、HEAD、PUT；OPTIONS/MKCOL/COPY/MOVE/DELETE、Depth/属性、条件覆盖和重试恢复不全 | 服务 |
| 写入恢复 | sync 后 rename 与正常错误清理已在；进程异常退出、重启恢复、未提交文件可见性、重复提交仍待证据 | 服务 |
| 统一读取与媒体 | preview 不消费 disposition；全部本地文件声明 Range，缺原格式与 BMP/MP4 carrier 能力判定及纯文本长度限制 | 服务、网页 |
| 取消 | 64 KiB 有界读/channel 有停止路径；Vue AbortController 不控制新窗口媒体 GET；关闭后的上游停止时间/字节数待验 | 服务、网页 |
| 原生预览 | PreviewURL 仍为 helper 和单测，没有实际桌面动作接线增量 | 桌面 |
| RunRust | 固定 8787 就绪/UI URL；任意 <500 响应可判就绪；子服务退出监测、主线程约定、优雅退出/排空及多平台 sidecar 未补齐 | 桌面 |

Host/Origin、正常原生/挂载客户端、改端口/IPv6 等仍需真实矩阵。新 Storage 不改变 main.rs 中词法路径过滤的现状；私有根保护与跨进程锁必须在实际入口生效。

## 4. Actions 与测试证据

本轮对当前 SHA 进行两次只读查询，均成功返回 `[]`：

| 仓库 | 被查 SHA | 运行/链接 |
|---|---|---|
| `napstablook666/guludrive` | `2704c6c804956f5c1126307d607dedbe0f4d8339` | `[]`，无同 SHA 记录 |
| `nekohy/guludrive` | 同上 | `[]`，无同 SHA 记录 |

查询命令形态：

```text
gh run list --repo REPO --commit 2704c6c804956f5c1126307d607dedbe0f4d8339 --limit 20 --json databaseId,workflowName,headSha,status,conclusion,url
```

没有本轮成功构建链接、候选下载链接或可用安装包。Rust workflow 仍只在 Ubuntu 执行 fmt/test/Clippy/build/Python smoke，未纳入原 Windows/Linux/macOS × amd64/arm64 × 原生/无界面十二产物的 sidecar 集成矩阵。源码增加 storage.rs 但缺模块声明，现有 cargo test 不覆盖该模块；没有新增接入/兼容测试。

旧 Go benchmark 的固定文件/偏移且消费整段响应方式没有改变；逐请求随机首字节、冷/热 AB 交替、1 GiB 并发和资源原始数据仍缺。小文件协议 smoke 不代表旧存储、媒体或客户端验收。

## 5. 性能、客户端及回退验收状态

| 指标 | Go 原始值 | Rust 原始值 | 差值/波动 | 已确认门槛 |
|---|---|---|---|---|
| 万项完整 PROPFIND P95，ms | 待测 | 待测 | 待测 | 各至少 100 次；下降至少 30% |
| 随机 1 MiB 首字节 P95，ms | 待测 | 待测 | 待测 | 各至少 100 次；下降至少 25% |
| 1 GiB 上传，并发 1，MiB/s | 待测 | 待测 | 待测 | 新旧各至少 5 轮 |
| 1 GiB 上传，并发 4，MiB/s | 待测 | 待测 | 待测 | 新旧各至少 5 轮 |
| 1 GiB 下载，并发 1，MiB/s | 待测 | 待测 | 待测 | 新旧各至少 5 轮 |
| 1 GiB 下载，并发 4，MiB/s | 待测 | 待测 | 待测 | 新旧各至少 5 轮 |
| CPU、峰值内存、临时空间 | 待测 | 待测 | 待测 | 同环境比较 |

固定数据及网络、同一环境交替旧版/候选，冷缓存/热缓存分开。未饱和时吞吐中位数提升至少 15%；达到可用带宽 90% 时维持水平并比较资源。延迟改善率 `(Go-Rust)/Go`、吞吐改善率 `(Rust-Go)/Go`，附逐请求样本、单位、P95 算法、波动和运行链接。当前无数值，不作达标推定。

**受控验证全部待验：** 同 SHA 原矩阵、两入口、旧密码/默认免登录/非回环边界、完整 DAV、媒体请求内容及 Range/206/416、背压与关闭停止传输、中断覆盖保留原文件、重试提交次数和临时文件恢复。

**真实客户端全部待验：** 浏览器与原生打开预览、图片/受限文本/PDF/音视频、DAV 挂载、大目录完整性、复制、取消和重试。普通 MP4 视频与 MP4 存储载体分别记录；支持随机读时验证跨段拖动及内容，不支持时验证顺播或下载。客户端体验与受控指标分别报告。

**回退演练待验：** 目前未取得同 SHA 候选，不在旧数据副本上尝试切换。后续须使用完整隔离副本，依次停止旧写者、确认候选身份与锁、读回旧数据、记录候选期新建/覆盖、取消与异常重启、停止候选、让旧版打开同一个候选写入后的副本并读回全部新增/覆盖数据。禁止两服务同时写同一份数据；恢复升级前快照不代表新增数据兼容。记录版本、命令/时间、进程/锁、数据清单、长度/内容和请求响应。

## 6. 修复后重新送验条件

1. 服务步骤接入 Storage，并补齐旧存储、授权/代理、密码、完整 API/DAV、逻辑载体读取与写入恢复；对现有 Go 副本、真实旧 manifest 和互斥锁形成兼容证据。
2. 为真实编译模块和生产入口增加针对性 Actions 验证；接入大目录集合查询后用确认样本测量，不从 SQL 次数推算性能达标。
3. 桌面/网页步骤完成原生预览、生命周期/sidecar 与媒体能力/取消交互。基线步骤补齐同环境原始对照样本。
4. 在取得修复分支推送和 Actions dispatch 的具体授权后提供同一集成 SHA 的原矩阵、Rust/两入口产物和日志，备齐隔离副本与客户端，恢复独立运行复测及回退读回。

当前没有已验收可用版本或正式安装使用方法，GULUDRIVE_SERVICE_BIN 仍只是开发入口。通过候选验收不自动发布或替换用户服务。本轮以 **「修复服务或性能」** 报告：新增的存储基础有价值，但必须进入真实运行链路并获得兼容与运行证据后再送验。
