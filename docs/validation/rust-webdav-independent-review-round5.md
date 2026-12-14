# GuluDrive Rust / WebDAV 第五轮独立验收

## 结论：退回「修复服务或性能」

审阅候选 `d3f21ec335cf7c913ce9828945587fa831658192`，分支 `kettu/daiguludrive-rust-guludrive-webdav`，日期 2026-12-14。

本轮确有实现进展：Rust 从 DAV 501 占位发展为本地文件 GET/HEAD/PUT、单项 PROPFIND；`/dav` 根路由增加专用 handler；Actions 新增 release 二进制上传。但该程序仍是独立本地目录服务器，尚未替代 GuluDrive 的 SQLite、云端对象、分段读取或原有启动路径。目录枚举、流式读写、上传临时文件隔离和协议兼容存在实质缺陷，验收未通过。

**下一责任步骤是「迁移 Rust 服务与 WebDAV」**：先完成真实存储与 API 兼容、修复本报告 P0/P1 项、提供同一集成 SHA 的 Actions 产物及协议结果，再交网页和桌面接入、独立复核。仅修复根路由或将 status 标成 ready 不满足返回验收的条件。

## 1. 本轮候选与证据强度

相对上一轮报告提交 `d82a10e`，仅以下文件变化：

- `.github/workflows/rust-service.yml`
- `rust/service/Cargo.toml`
- `rust/service/src/main.rs`

实现提交为 `eee86fd`、`d3f21ec`。本轮网页、桌面分支 `*-web-preview-5`、`*-desktop-5` 均指向同一候选 SHA；`cmd/`、`ui/`、`app/`、`web/`、`core/`、`internal/` 没有新增集成变更。`git diff --check d82a10e..HEAD` 通过，仅代表 diff 空白检查。

### Actions 查询记录

执行以下只读查询，两仓库结果均为 `[]`：

```text
gh run list --repo napstablook666/guludrive --commit d3f21ec335cf7c913ce9828945587fa831658192 --limit 20 --json databaseId,workflowName,headSha,status,conclusion,url
gh run list --repo nekohy/guludrive --commit d3f21ec335cf7c913ce9828945587fa831658192 --limit 20 --json databaseId,workflowName,headSha,status,conclusion,url
```

对 fork 中 `eee86fd` 的附加查询也为空；两个 remote 的同名分支 `git ls-remote` 查询均无返回引用。当前证据中没有可下载的同 SHA 候选、成功运行链接或可执行复测记录。

本报告的缺陷结论来自完整 Rust 服务源码和直接消费契约的静态审阅，**不是实际 HTTP 运行结果**。编译、真实挂载、浏览器播放、流量取消和回退演练全部保留待验状态。不得将以下复现用例写成已通过或已执行。

## 2. 应保留的改进

1. `/dav` 已转交 `dav_root`，后者复用 `dav`，修正根请求缺少 `Path<String>` 提取参数的问题。
2. 默认地址仍为 `127.0.0.1:8787`；非回环且没有 `GULUDRIVE_PASSWORD` 时启动返回错误；Bearer 值比较与 Host/Origin 检查保留。
3. Actions 在格式、测试、Clippy 后增加 `cargo build --release -p guludrive-service`，上传 `rust/target/release/guludrive-service`。这是新增的产物路径配置，尚无成功运行佐证。

## 3. 按优先级退回的缺陷

### P0：存储与登录契约尚未迁移

证据：`rust/service/src/main.rs:114–121` 只创建环境变量指定的本地目录；服务依赖仅 axum、tokio、tower-http。没有 SQLite、manifest、账户授权、云端 backend、共享逻辑读路径、实例锁或持久化设置加载。

`core/fs.go` 明确 Open 返回逻辑载荷；`internal/store/store.go:1–3` 说明本地文件仅为上传 spool，旧文件由 SQLite 与远端载体共同表示。Rust 当前直接按 `data/path` 读取普通文件，不等价于读取旧数据。Rust PUT 只发布普通磁盘文件，没有建立旧版所需的 namespace/object/manifest 记录，因此没有候选新增数据可被旧版读回的兼容保证。

认证仅取环境变量，不读取已有 bcrypt 设置；回环升级时省略该变量会进入免登录，与“升级保留旧密码”冲突。只接受 Bearer，未保留网页会话及 WebDAV Basic 认证。没有共享数据目录单写者保护。

**修复完成条件**：隔离副本读取旧数据库及 BMP/MP4 云端样本；保留旧密码、账户、代理和外链权限；新建/覆盖后旧版可读；双进程争用同一数据目录时第二个写者明确退出。

### P0：PUT 临时路径可覆盖已有文件，且并发相互干扰

证据：`main.rs:98–103` 使用 `target.with_extension("guludrive-uploading")`，随后 `fs::write` 和 `fs::rename`，没有独占创建、唯一 ID、写入条件、事务或恢复日志。

静态反例：

- 上传 `report.txt` 会将 `report.guludrive-uploading` 作为临时文件；后者若本来是用户文件，将被截断覆盖，再被重命名走。
- 上传目标本身为 `report.guludrive-uploading` 时，临时路径与目标相同；`fs::write` 直接改写原文件，磁盘错误或写入中断时原文件保留要求失效。
- 同时上传 `report.txt` 与 `report.pdf` 共用同一临时路径，可能混写、互相重命名或由失败分支删除另一请求的临时数据。
- 进程在 write 成功、rename 前退出后，没有启动恢复或孤儿清理机制。成功路径也没有 fsync 和提交日志，未建立耐久性证据。

**修复完成条件**：私有目录内唯一且独占的临时对象，提交前不触及原文件；保留条件覆盖/冲突语义；失败、取消、重试及启动恢复清理；在 Actions 注入短写、磁盘错误和进程中止，验证原文件内容、目录与 jobs 均一致。

### P1：PROPFIND 没有目录枚举，XML 与 DAV 方法不完整

证据：`main.rs:56–62` 只对目标执行一次 metadata，永远输出单条 response；没有 read_dir、Depth 或属性请求处理。href 只取本机 basename，没有 `/dav/` 前缀、URL 编码、XML 转义或目录尾斜杠；包含 `&` 的名称会破坏 XML。`:95–105` 除 GET/HEAD/PUT/PROPFIND 外均返回 405。

因此含 10,000 项目录的 Depth:1 请求不返回完整目录；即便耗时很短也不构成性能达标。OPTIONS、MKCOL、COPY、MOVE、DELETE 等旧版方法缺失，真实挂载、复制和整理文件缺少兼容基础。旧版方法与 href 契约见 `app/dav.go:44–48,66–78`。

**修复完成条件**：协议测试核对每个 href 与属性、目录及中文/特殊字符路径、完整项目数、Depth 行为和旧版方法；随后用真实客户端挂载。

### P1：读写整包缓冲，与大文件及取消要求冲突

证据：`main.rs:77–87` 按所选范围一次分配 Vec，完整 read_exact 后才构造响应；HEAD 也先读完整文件。`:101` 把整个上传累积在内存，硬上限 256 MiB。

- 1 GiB 上传必然触发该上限，尚未进入磁盘提交；与确认的吞吐样本直接冲突。
- 1 GiB 全文件下载需要约 1 GiB 用户态数据缓冲，四并发约 4 GiB，仅计数据部分；这是代码分配推算，不是 RSS 实测。
- 首字节前已读完整目标范围；客户端断开后缺少显式请求取消传播及分段源流关闭路径；没有流式背压实现。

**修复完成条件**：有界缓冲的流式读取和上传 spool，取消传播到实际云端请求；测量首字节、内存/临时空间、取消后新增传输量和清理结果。

### P1：Range、空文件与预览响应错误

证据：`main.rs:68–87`。

- `Range: bytes=0-3` 读取 4 字节文件会返回 200 且省略 Content-Range；合法范围覆盖全文件仍应为 206。
- suffix range `bytes=-1` 返回 416，即使文件非空；不保留旧读取路径的 Range 行为。
- 空文件无 Range 时长度算成 1，read_exact 失败，走 500，而非正常空响应。
- MIME 恒为 `application/octet-stream`，没有 disposition 或文本长度策略。所有本地普通文件均声明 bytes；没有按 manifest 区分原视频与 MP4 存储载体能力。

服务仅注册 `/api`、`/api/status`、`/dav` 与 `/dav/{*path}`，缺少网页调用的 `/api/file?path=...&disposition=inline`、目录 API、登录/API 设置和 `/download` 链接契约。`web/src/views/FilesView.vue:41–45` 的预览链接在 Rust Router 上没有对应 handler。

**修复完成条件**：共用逻辑文件读取及能力判断；206/416、完整范围、suffix、空文件、跨段内容核对通过；以浏览器实际请求、响应头和内容验证图片、受限文本、PDF、普通视频与 MP4 载体行为。

### P1：路径边界与正常来源兼容仍有缺口

`safe_path` 在 `main.rs:41–47` 静默跳过 `..` 等组件，而非返回无效路径；随后 metadata/open/write 会跟随已有符号链接，未证明路径最终位于数据根内。非法路径可别名到另一正常路径，链接可能跨出根目录。

Host 校验只在 Host 存在时执行；默认 Origin 固定为 `http://127.0.0.1:8787`，虽允许 localhost Host，但正常 `Origin: http://localhost:8787` 被返回 403；更换监听端口也未同步派生默认 Origin。非回环通配地址或 IPv6 的 Host 表示需按实际客户端验证，尚无证据。

**修复完成条件**：在所属边界验证规范路径及链接解析，拒绝根外访问；将有效监听地址、受信主机/来源和正常无 Origin 挂载客户端分开验证，覆盖 localhost、IPv4、IPv6、改端口和恶意来源。

## 4. 最终运行路径与构建矩阵

- 无界面 `cmd/guludrive/main.go:13` 仍调用 Go `command.Run`。
- 原生窗口 `ui/cmd/desktop/main.go:25–27` 仍调用同一 Go 服务并启动 MyGo。
- Rust 尚未承载 Vue 或接入上述两个入口；网页与桌面本轮没有额外集成变化。
- Rust workflow 仅 ubuntu-latest：fmt、workspace test、Clippy、Linux release binary。服务目录只有 Cargo.toml 与 main.rs，main.rs 无测试模块；没有服务黑盒协议、升级、回退或客户端任务。格式和编译结果仍待 Actions 实测。
- `.github/workflows/release.yml` 原有 Web 构建及 `make matrix` 的十二个 Go 产物路径保留，但没有同 SHA 构建证据或 Rust 打包接入。后续应通过不发布的 Actions 入口验证原矩阵、原生和无界面候选，避免通过发标签触发发布来取得验证。

## 5. 性能对照与已测范围

| 指标 | Go 原始值 | Rust 原始值 | 差值 / 波动 | 验收目标与现状 |
|---|---|---|---|---|
| 万项目录完整 PROPFIND P95 | 待测 | 待测 | 待测 | 至少 100 次，下降 30%；当前 Rust 未枚举子项 |
| 随机 1 MiB 首字节 P95 | 待测 | 待测 | 待测 | 至少 100 次，下降 25%；需真实分段路径 |
| 1 GiB 上传，并发 1/4 | 待测 | 待测 | 待测 | 各至少 5 轮；当前 256 MiB 上限阻断用例 |
| 1 GiB 下载，并发 1/4 | 待测 | 待测 | 待测 | 各至少 5 轮；待验证内存及首字节 |
| CPU / 峰值内存 / 临时空间 | 待测 | 待测 | 待测 | 未饱和中位吞吐提升 15%；饱和时维持可用带宽 90% |

每组必须固定数据与网络，Go/Rust 交替，冷/热缓存分开；原始 CSV/JSON、P50/P95、差值和波动及 run URL 一同交付。`go-baseline.yml` 仍是 benchmark 入口；本轮没有新实测证据。

受控环境完成项：源码与直接调用契约审阅、diff 空白检查、远程 Actions/分支引用查询。受控 HTTP、性能采样：待验。真实客户端挂载、大目录、复制、取消和重试：待验。原生打开网页预览、旧密码升级、非本机边界：待验。普通视频/MP4 载体的内容与 Range、关闭预览停止流量：待验。

## 6. 回退演练：待验及恢复条件

缺少可用同 SHA 候选及 SQLite/云端兼容实现，本轮没有执行数据切换。当前 Rust 环境变量启动方式只是开发程序入口，不应作为替换用户服务的使用方法；暂无经独立验收的可用版本或安装包。

拿到修复后的 Actions 产物后，由服务迁移步骤准备隔离数据副本并完成以下记录，再交独立复测：

1. 停止副本写入，记录旧版可见路径、内容、长度、账户与已有密码状态，保存可恢复副本。
2. 确认旧进程退出及锁释放，再启动候选；旧数据和授权读回通过后，新建文件、覆盖文件、创建目录并记录提交结果。
3. 对另一覆盖写入注入中断、取消与重试，验证原文件保留、没有重复发布、失败临时文件得到清理；干净停止候选并确认无活动写入。
4. 旧版只对候选运行后的同一隔离副本启动，读取全部旧数据及步骤 2 的新增、覆盖结果；核对内容和目录记录，不以恢复升级前快照替代新增数据读回。
5. 记录每次启动的产物版本、命令、时间、锁状态、读回差异和恢复结果；任一新增数据遗漏则保持待修，保留副本供排查。

## 7. 服务步骤的返回验收清单

- 修复 P0 临时路径覆盖与并发冲突，完成 SQLite/云端/旧密码和单写者兼容。
- 实现完整 DAV、现有 API/下载链接、能力化共享读取、流式写入、取消与恢复；增加以上最小反例的真实服务回归测试。
- 接入两个真实启动入口及前端，移除误导性 `dav: ready`/`preview: shared-file-reader` 声明或以实际能力支撑它们。
- 给出同一集成 SHA、不发布的 Actions 成功记录、原矩阵及可下载候选。需要的远程操作是将候选分支推送到 fork 并 dispatch 验证 workflow；须按任务授权处理，单独的本地 workflow 文件不等于运行结果。
- 交付原始性能对照、真实客户端记录和隔离副本回退读回结果。达到上述前提后再进入独立验收，避免仅修改状态文字或单个路由后重复送验。
