# GuluDrive Rust 独立复测（第三轮）：继续修复服务

## 结论

**验收未通过，建议选择「修复服务或性能」，退回「迁移 Rust 服务与 WebDAV」。** 本轮 `2a23715036c3137d10e360cb4744a2fd705e5cc6` 仅修改 `rust/service/src/main.rs` 的请求认证及 Host/Origin 处理，修正了前一轮指出的两个具体控制流问题：非回环且无密码时现在会在绑定前报错；配置密码时会比对 `Authorization: Bearer <密码>`。但 DAV 仍固定返回 501，健康状态仍明确报告 `dav: pending`，无文件系统、SQLite 映射、上传下载或共享读取路径，也没有连接现有 Go API、桌面及无界面启动入口。故服务迁移和本步运行验收条件均未达到。

本结论是源码审阅和 Actions 查询，不是候选版本运行验证。没有同 SHA Actions 运行记录或二进制产物；性能、客户端、预览/取消、中断写保护和回退读回均为**待验**，不得视作通过。

## 审阅对象与证据

- 工作区：`D:/AI/guludrive-worktrees/kettu-daiguludrive-rust-1181e7d7`
- 分支：`kettu/daiguludrive-rust-guludrive-webdav`
- 被审 SHA：`2a23715036c3137d10e360cb4744a2fd705e5cc6`
- 相对前次审阅提交 `be3419d`，差异仅为 `rust/service/src/main.rs`；本步报告提交另列于 Git 历史。
- 静态检查：检查该提交完整 diff、服务入口、Rust Actions workflow，并用 GitHub CLI 查询 fork (`napstablook666/guludrive`) 与 origin (`nekohy/guludrive`) 对完整 SHA 的 workflow runs；两处均返回空列表 `[]`。
- 没有本机构建或编译测试，遵循仓库要求；没有可用候选产物，因此未运行服务、浏览器预览、DAV 客户端或数据副本回退演练。

## 本轮确实改善的部分

`rust/service/src/main.rs`：

- `main` 将非空 `GULUDRIVE_PASSWORD` 保存为 `auth_secret`，非回环且无密码现在返回启动错误；此前计算条件导致该保护永远不触发。
- 统一 `check_request` 对配置密码要求 `Authorization: Bearer ...` 与配置值相符，并核对 Host 与 `allowed_host`；有 Origin 时须匹配配置的 `GULUDRIVE_ORIGIN`。
- handler 统一返回 `Response`，消除了前轮指出的 DAV handler 不同返回元组类型风险。

以上仅是源码逻辑检查。没有 Rust 编译/测试运行记录，不能声称已由 Actions 验证。升级旧密码是否保留、密码安全存储及网页/桌面客户端如何提供凭据也没有实现或运行证据。

## 尚未满足的服务与边界要求

### P0：WebDAV 仍为占位，迁移主目标尚未实现

`rust/service/src/main.rs` 的 `dav` 对 `/dav` 及 `/dav/{*path}` 任意方法仍返回 `501 Not Implemented` 和 `filesystem backend pending`。`/api`、`/api/status` 只返回硬编码 JSON，内容 `dav: pending`；没有文件读取、目录列举、PROPFIND、Range、上传、原子覆盖、取消清理或下载链接实现。所谓共享读取路径没有对应实现。

当前 `.github/workflows/rust-service.yml` 只运行 Ubuntu 上的格式检查、Rust workspace tests 和 Clippy；没有上传可运行产物、黑盒协议及旧数据升级测试，也没有覆盖项目原有 12 项 Windows/Linux/macOS × amd64/arm64 × native/no-ui 构建矩阵。

### P0：认证/来源规则与产品入口尚未形成可用契约

当前认证是服务内直接比较环境变量明文值，不是旧版账户/密码或会话集成。全新本机默认免登录看起来符合意图，但没有实际网页、原生、API、DAV 联合运行验证。配置密码后仅靠通用 Bearer 头，未证明浏览器端及挂载客户端能按现存契约认证；状态端点现在也纳入同样认证检查，兼容性没有测试。

Host 按监听 IP/端口拼接字符串作严格相等比较。尚未验证客户端实际发送的 Host（包括代理、别名及 IPv6 格式）与该值兼容。`GULUDRIVE_ORIGIN` 未设置时，任何带 Origin 的请求都会被拒绝；需要验证本机网页同源和正常原生/挂载无 Origin 行为。当前实现没有 peer 来源检查；只能确认代码对 Host/Origin 请求头作上述处理，不能推断已完成全部“浏览器来源”保护。

### P0：双启动路径、网页预览和桌面仍未接通

此前审阅发现 `cmd/guludrive` 与 `ui/cmd/desktop` 仍由 Go `app/command.Run` 启动；本轮提交没有修改这些入口，也没有 Rust/no-ui 运行契约。网页已有的 `disposition=inline|attachment` 参数没有本轮后端消费证据；Rust 仍没有 `/api/file`，所以无法证明预览返回内联内容、浏览器 Range 或关闭后停止传输。桌面打开网页预览、真实 WebDAV 挂载及大目录/复制/取消/重试均未验证。

## Actions、性能与运行证据

| 项目 | 本轮证据 | 验收状态 |
| --- | --- | --- |
| 本 SHA Actions | fork 和 origin 的 `gh run list --commit 2a23715036c3137d10e360cb4744a2fd705e5cc6` 均返回 `[]` | 待验 |
| 二进制/安装产物 | 未取得 | 待验 |
| 12 项原构建矩阵、Rust 格式/测试/Clippy | 没有同 SHA 运行链接或日志 | 待验 |
| Go 与 Rust 的万项 PROPFIND、随机 1 MiB 首字节、1 GiB 并发传输 | 无原始样本、运行链接或候选服务 | 待验 |
| 本机免登录、升级保留旧密码、非回环设密、Host/Origin | 仅静态检查部分 Rust 逻辑 | 待验 |
| 原生/no-ui 启动、网页预览及真实 DAV 挂载 | 未执行、未取得产物 | 待验 |
| MP4 存储载体/普通视频 Range、206/416、取消停止传输 | 无请求/响应和内容证据 | 待验 |
| 上传中断保留原文件、重试去重、临时文件清理 | 无运行证据 | 待验 |
| 停写切换、写入新增数据、旧版回退读回 | 未在数据副本演练 | 待验 |

性能指标仍以已确认方案为准：冷热缓存分开，同环境新旧交替；万项完整 PROPFIND P95 至少 100 次、下降 30%；随机读取 1 MiB 首字节 P95 至少 100 次、下降 25%；1 GiB 上传/下载在并发 1 与 4 各至少 5 轮，未饱和时吞吐中位数提升 15%，并记录带宽达可用 90% 时的吞吐、CPU、内存及临时空间。当前没有任何新旧版原始数值、差值、波动或 Actions URL。受控测量与真实客户端体验应分别列证。

## 退回服务负责人后的完成条件

1. 提交可用 Rust 文件服务并接入现有 API、DAV、下载、SQLite/旧数据及云端授权/代理/链接权限；确保桌面与 no-ui 入口调用同一服务，且无双写。
2. 建立可验证的升级密码与客户端认证契约；按实际监听配置覆盖本机免登录、非回环先设密、Host/Origin/别名/IPv6，以及正常挂载客户端行为。
3. 由 Actions 对同一集成 SHA 运行 Rust 检查、必要的黑盒/升级/中断恢复测试及原项目构建矩阵，提供运行链接、日志和可下载候选产物。
4. 完成网页预览与服务响应契约，验证图片、受限文本、PDF、音视频、Range 状态及关闭取消；区分普通视频与 MP4 存储载体。
5. 在隔离副本停止旧版写入后切换，写入新增数据，再回退旧版读回新增和既有内容；保留可重现操作记录及差异。不得用恢复旧快照代替新增数据读回，也不得让两套服务同时写同一数据。
6. 补齐基线实际运行和性能原始数据，逐项列中位数/P95、差值、波动、样本条件及 run URL；真实客户端证据单列。

本报告不改动被审服务、网页或桌面实现，也没有执行远端操作。取得以上修复和同版可运行证据后，再对集成版本独立复测；候选验收通过不代表自动发布或替换用户运行环境。
