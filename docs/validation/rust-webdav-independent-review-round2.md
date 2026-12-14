# GuluDrive Rust 独立复测（第二轮）：退回修复服务

## 结论与本轮进展

**验收未通过，结果为「修复服务或性能」，退回「迁移 Rust 服务与 WebDAV」。** 本轮新增 Rust HTTP 骨架，但尚未实现文件后端，WebDAV 固定返回 501；同时存在 Rust 返回类型冲突及认证、非回环监听和 Host/Origin 边界缺陷。网页仅新增查询参数，后端仍固定附件下载。缺少可运行候选产物，性能、真实客户端及回退演练继续待验。

基线的四项具体修复值得保留：测试 helper 已支持 `testing.TB`；PROPFIND 使用字符串方法名；Range 对应文件实际内容扩为 2 MiB；万项目录仅一项分配有效载荷，移除了原约 9.77 GiB 的无关分配。以上为源码复查通过，不等于 Actions 编译或性能验收通过。后续仍需基线负责人补足实测与采样口径，本轮优先由服务负责人交付真实文件服务和可靠启动边界。

## 审阅版本及方法

- 工作目录：`D:/AI/guludrive-worktrees/kettu-daiguludrive-rust-1181e7d7`。
- 分支：`kettu/daiguludrive-rust-guludrive-webdav`。
- 被审集成 SHA：`a3a72f16e70120217fc8a0b14e6e9e2fa95e5200`。
- 第一轮报告提交：`f821c79`，文档 `docs/validation/rust-webdav-independent-review.md`。
- 本轮集成：`73e9e95`（修正 Go 基线夹具）、`f6c6088`（Rust 服务骨架与 CI）、`485a843`（网页查询参数）；共 7 个文件，114 行新增、8 行删除。
- 本轮执行：源码及入口审阅、提交差异、`git diff --check f821c79..HEAD`、GitHub Actions/远端分支只读查询。格式检查通过。
- 未取得候选可执行文件；本轮没有运行候选服务、挂载、性能测试或回退演练。所有编译、构建及编译型测试均须在 GitHub Actions 执行。

## 服务负责人必须完成的修复

### P0：当前 Rust DAV handler 有返回类型冲突

`rust/service/src/main.rs:19-21` 的 `dav` 声明 `-> impl IntoResponse`。失败路径返回 `check_request` 的 `(StatusCode, &'static str)`，成功路径返回三元组 `(StatusCode, [(header, value); 1], &str)`。`impl Trait` 要求各返回分支具有同一具体类型，这两个元组不同；仅各自实现 `IntoResponse` 不会自动统一。

这是源码类型结论，尚无 Actions 错误日志。服务负责人应统一具体响应类型，再用 Actions 的 `cargo fmt --all -- --check`、`cargo test --workspace --all-targets`、`cargo clippy --workspace --all-targets -- -D warnings` 验证。本轮新增文件明显尚未按 rustfmt 排版，格式检查也需取得实际通过记录。

### P0：非回环设密检查恒不触发，认证没有验证凭据

证据：`rust/service/src/main.rs:24-27,32-37`。

- `require_auth = 密码非空 || !addr.ip().is_loopback()`，紧随其后的 `if !is_loopback && !require_auth` 永远为假。因此非回环、空密码配置仍会走到监听绑定，而不是启动失败。
- `check_request` 仅判断 `Authorization` 头是否存在；密码只用于计算布尔值，没有保存或验证。任意无效头值都满足该判断。它既未接入旧密码哈希，也未实现实际的账户或会话验证。
- `status` 路由没有调用 `check_request`，应按现有 API 契约明确哪些状态公开，避免设密后各入口语义不一致。

完成条件：非回环且未设密在绑定前失败；设置密码后校验真实凭据，保留升级密码、会话与已有客户端契约；全新本机网页、原生、API、WebDAV 按任务要求默认免登录。用独立配置副本覆盖空密码、错误凭据、任意 Authorization、正确凭据、升级旧密码和重启保持，不以“头存在”替代认证。

### P0：Host/Origin 仅检查头是否存在

证据：`rust/service/src/main.rs:26`。只有 DAV 路径传入 `write=true`，且规则只是“有 Origin 但没有 Host”时返回错误；存在 Host 时不核对允许主机，也不比较来源，根路径传入 false，状态路由不经过该函数。

完成条件：在统一请求边界按实际监听/允许来源校验 Host 与浏览器 Origin；有恶意或不匹配来源时阻止访问，同时保留无 Origin 的正常原生与挂载客户端。补 Host 不匹配、跨来源、正常同源、无 Origin DAV 客户端的协议验证。

### P0：文件服务仍是占位实现，入口未接入

- `main.rs:21` 对 `/dav` 和 `/dav/{*path}` 的所有方法固定返回 `501 filesystem backend pending`。
- `/api`、`/api/status` 只返回硬编码 JSON，含 `read_path: shared` 字符串；并不存在共享文件读取实现。根路径只返回一行纯文本，没有 Vue 页面。
- `rust/service/Cargo.toml` 只有 Axum、Tokio、tower-http 依赖；50 行入口没有 SQLite、目录、云端账户、下载、上传、重试或原子提交逻辑。
- `cmd/guludrive/main.go:13` 及 `ui/cmd/desktop/main.go:24` 仍调用 Go `app/command.Run`，后者 `app/command/run.go:70-75` 仍启动 Go `app.Open` 及 handler。仓库内没有将这两个入口接到 `guludrive-service` 的运行代码。

完成条件：实现并接入真正的 Rust 文件服务，保留 SQLite、云端授权、代理、链接权限及 `/api`、`/dav/`、下载契约；双入口共享同一服务和数据锁；上传中断保持原文件、取消结束活动读取、重试不重复提交。交付启动参数、数据目录选择、与旧版交替运行方法及 Actions 产物，勿以健康检查或 501 路由作为接口验证完成。

## 网页与桌面的剩余责任

### 网页：查询参数尚未被后端消费

本轮 `FilesView.vue:41-49` 区分 `disposition=inline` 和 `disposition=attachment`。但 `app/files.go:300-350` 的 GET/HEAD 仍调用固定 `fileHeaders`，第 334 行始终返回 `Content-Disposition: attachment`，函数不接收请求或 disposition；Rust 服务也没有 `/api/file`。

因此第一轮的预览问题仍在：参数名称不是已生效的响应契约。网页与服务负责人先约定可用接口；保留原下载语义，在共享文件读取上提供内联展示/受控渲染，补受限长度文本、图片/PDF/浏览器可播音视频、错误反馈、关闭取消及实际网络证据。普通视频与 MP4 存储载体必须分开验收。

### 桌面：暂无新实现或运行证据

本轮没有桌面改动。待服务契约与产物就绪，桌面负责人补原生与 no-ui 启动、原生打开网页预览、真实挂载、大目录、复制、取消、重试和异常恢复记录。交叉编译结果与真实系统运行证据分列。

## 基线修复的接受范围与剩余缺口

已接受的源码修正见开头；测量合格仍需以下证据：

- `app/server_baseline_test.go:57-64` 现在始终读取 item-00000 的固定区间，内容全为 0x5a，不是随机偏移或跨段读取。`coreEntry` 统一标 2 MiB，而其余 9,999 项没有有效载荷；该夹具适于限定的协议烟测，不代表真实载体存储。
- 只检查 HTTP 状态并丢弃 `io.Copy` 错误，没有核对响应区间、长度、内容以及万项目录完整项目集合。
- `.github/workflows/go-baseline.yml` 未增加逐请求采样、P95/TTFB、冷/热分组、AB 交替、1 GiB 并发 1/4 各五轮或资源峰值采集。`go benchmark ns/op` 及默认五次重复仍替代不了这些验收指标。
- 需补至少 1 GiB 的 BMP 分段样本和 MP4 存储载体、普通浏览器可播视频及有效/越界 Range；为实际支持随机读的路径断言跨段字节内容、206、416，其余按能力顺播或下载。

## Actions 与产物：本轮仍待取得

2026-12-14 本轮只读查询结果：

| 查询 | 结果 | 意义 |
| --- | --- | --- |
| fork 与 origin 按完整集成 SHA `a3a72f1…` 查询 Actions | 均 `[]` | 没有取得该集成版运行链接 |
| fork 按完整 `73e9e95…`、`f6c6088…` 查询 Actions | 均 `[]` | 没有取得基线修复或服务骨架的运行链接 |
| fork 按 `rust-service.yml` 查询 workflow | HTTP 404，默认分支没有该 workflow | 当前本地 CI 配置尚不构成实际执行证据 |
| 两个远端查询当前集成分支 | 均无匹配 ref | 本轮未取得可用于触发验证的远端分支 |

新增 `.github/workflows/rust-service.yml` 只在 Ubuntu 执行格式、测试及 Clippy，没有二进制构建产物上传、黑盒协议/升级/取消测试或原构建矩阵。既有 `release.yml` 的十二组合仍需同集成 SHA 的 Actions 记录（Windows/Linux/macOS × amd64/arm64 × 原生/no-ui），并单独记录真实客户端运行情况。

后续需要用户明确批准具体远端推送和非发布 Actions 触发；负责人应交付 run URL、完整 SHA、原始日志与可下载产物。查询入口：[fork Actions](https://github.com/napstablook666/guludrive/actions)、[origin Actions](https://github.com/nekohy/guludrive/actions)；这两个入口不是成功运行记录。

## 性能对照：原始值、差值与波动均待测

| 指标 | 固定条件及样本数 | Go | Rust | 差值/波动 | 门槛 | run URL |
| --- | --- | --- | --- | --- | --- | --- |
| 万项完整 PROPFIND P95 | 同机同数据、冷热分组、交替测试，各至少 100 次 | 未取得 | 未取得 | 待测 | 耗时下降至少 30% | 未取得 |
| 随机 1 MiB 首字节 P95 | 同网络、有效随机读样本、冷热分组，各至少 100 次 | 未取得 | 未取得 | 待测 | 耗时下降至少 25% | 未取得 |
| 1 GiB 上传吞吐中位数 | 并发 1/4，各至少 5 轮 | 未取得 | 未取得 | 待测 | 未饱和提升至少 15% | 未取得 |
| 1 GiB 下载吞吐中位数 | 并发 1/4，各至少 5 轮 | 未取得 | 未取得 | 待测 | 未饱和提升至少 15% | 未取得 |
| 带宽已达 90% 的传输 | 比较 CPU、内存、临时空间及稳定性 | 未取得 | 未取得 | 待测 | 保持吞吐水平 | 未取得 |

原始样本应带版本、时间、网络、数据/缓存条件、操作序号、状态、字节数、首字节/完成耗时和错误；给出中位数、P95、极值或离散度。受控环境与真实挂载体验独立报告。当前没有可用 Rust 候选版，故没有版本启动指南、安装包或吞吐改善结论。

## 运行验收与副本回退演练：继续待验

以下均缺候选产物和运行证据：原生/no-ui 启动与网页预览、新装免登录/升级保密/非回环先设密/Host/Origin、真实 DAV 客户端、大目录与复制、随机读/拖动、取消、上传中断保持原文件、重试和临时清理。

现行 Go `app/file_response.go` 按 `CarrierKind == "mp4"` 去掉 Range/If-Range 并返回 `Accept-Ranges: none`；本轮没有改变或实测该策略。文件扩展名 `.mp4` 与 MP4 存储载体不是同一属性；复验必须留存实际请求头、Content-Range、响应内容和上游读取终止证据。

回退验收按第一轮方案继续，必须在隔离副本执行：

1. 持有旧版/候选版 Actions 产物及完整 SHA；停写、排空任务，关闭旧版，保留初始副本与内容/映射/权限清单。
2. 候选版独占工作副本启动，验证旧数据和密码；新增目录及文件，覆盖测试文件，登记提交及实际字节内容。
3. 中断覆盖上传，确认原文件仍可读；重试确认单次有效提交和临时清理；关闭预览并记录读取/传输及时停止。
4. 候选版停写、退出并释放锁，保留写入后的副本；旧版在该副本启动并读回全部新增/覆盖及旧数据，比较内容、大小、映射、权限和链接。
5. 若需逆迁移，在额外副本验证转换后再由旧版读回；保存命令、日志、差异和失败副本。恢复升级前快照不满足“新增数据仍可读”的验收条件。两套服务不得同时写同一数据。

本报告没有将以上方案记为演练通过。补齐服务、前后端契约和同版产物后，由独立验收负责人对修复后的完整集成结果重新复测；仅候选版验收通过不自动发布或替换用户运行服务。
