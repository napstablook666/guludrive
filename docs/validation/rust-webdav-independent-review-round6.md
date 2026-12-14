# GuluDrive Rust / WebDAV 第六轮独立验收

## 结论：退回「修复服务或性能」

审阅集成候选 `13fd7389addb75f3e211099cc89bf0a7af97a4b3`，日期 2026-12-14。第五轮的整包缓冲、固定临时名、目录不枚举和基础 Range 错误已有源码层面的修正。但 Rust 仍是本地磁盘目录服务器，没有兼容旧 SQLite、云端载体、密码、账户或下载链接。两个产品入口现在直接切向该不完整服务，形成新的实际启动回归。

**验收未通过，下一责任步骤为「迁移 Rust 服务与 WebDAV」**。服务步骤应先完成真实存储和 API 契约，再交桌面步骤修复启动生命周期、打包及预览交互。本报告记载静态缺陷、可执行复现条件与待验清单；没有把源码修正、smoke 脚本存在或 workflow 配置当作运行通过。

## 1. 集成版本与本轮增量

相对上一轮报告 `fbe1579`，集成 `7c70148`（服务）与 `968c94f`（入口及原生预览辅助），合并为 `13fd738`。变化共九个文件：

- `.github/workflows/rust-service.yml`
- `app/command/rust.go`
- `cmd/guludrive/main.go`
- `rust/service/Cargo.toml`
- `rust/service/src/main.rs`
- `rust/service/tests/smoke.py`
- `ui/cmd/desktop/main.go`
- `ui/preview.go`
- `ui/preview_test.go`

本轮网页分支指向 `7c70148`，桌面分支指向 `968c94f`；网页 Vue 文件没有本轮修改。`git diff --check fbe1579..HEAD` 通过，仅为空白检查。

## 2. 已改善事项：源码确认，运行待验

| 第五轮问题 | 第六轮变化 | 独立判断 |
|---|---|---|
| GET/HEAD 整段缓冲 | `main.rs:113–133`，64 KiB 读取缓冲、容量 4 的 channel；HEAD 提前返回 | 有界流式实现已出现；接收方丢弃后发送失败会停止生产，不再声称完全没有背压或取消路径；实际停止延迟与流量待测 |
| PUT 256 MiB 限制及整包缓冲 | `main.rs:147–162`，Body stream 逐块写盘、sync_all 后 rename | 旧硬限制已移除，1 GiB 用例具备入口；容量、故障及恢复未实测 |
| 固定临时名碰撞 | 改用 NamedTempFile 独占随机名 | 第五轮 report.txt/report.pdf 共用临时名的反例已修正；残留恢复与可见性见下文 |
| PROPFIND 只有目标项 | `main.rs:60–82`，非 Depth:0 枚举一级子项、转义 XML、编码 href | 目录子项代码已实现；完整数量、Depth 与属性契约仍需验证 |
| 全范围 200、suffix 416、空文件 500 | 单独 partial 标记，suffix 支持，零长度提前返回 | 对第五轮三个基本反例已有修正；条件及多范围语义仍有缺口 |
| 无预览路由、MIME 固定 | 增加 `/api/file`，MIME 由扩展名推断 | 路由存在；disposition、文本限长、载体能力与浏览器状态未完成 |
| 两入口仍启动 Go | 两入口改为 RunRust | 调用切换真实存在，但 API、打包和生命周期尚未闭合 |
| 无协议测试入口 | 新增 Python smoke 并接入 Actions | 有基础黑盒脚本；无成功 run 记录，覆盖范围不足以证明产品可用 |

## 3. 阻断验收的服务缺陷

### P0：旧数据、旧密码和单写者契约未实现

`rust/service/src/main.rs:169–176` 只打开 `GULUDRIVE_DATA_DIR` 或相对当前目录的 `data`，认证仅来自 `GULUDRIVE_PASSWORD`。依赖和完整服务源码没有 SQLite、manifest、云端 backend、bcrypt 设置加载或实例锁。

旧版 `app/private.go:16–28` 默认私有目录在可执行文件旁，并持有 instance.lock；`internal/store` 的逻辑文件需要数据库、远端对象和载体偏移。新启动器默认切至工作目录下 data，既不沿用旧目录，也没有读取旧数据库；升级结果将表现为旧逻辑文件缺席。若手动指向旧私有目录，DAV 又会将本地数据库、临时 spool 等私有文件作为普通文件暴露，而非映射逻辑文件。

已有密码也不从 SQLite 导入；回环升级而未设置环境变量时进入免登录。单独使用 Bearer 不兼容原网页会话及已设密码的 Basic DAV 客户端。两服务在不同端口仍可指向同一目录，缺少单写者锁。

修复与复测：在隔离副本上加载旧设置、namespace、manifest、账户授权和代理；读取 BMP/MP4 逻辑内容；确认旧密码在 UI/API/DAV 上仍有效。两个进程以不同端口争用同一副本，第二个写者应退出。新建及覆盖后旧版读回内容，禁止靠恢复旧快照代替该验证。

### P0：启动器已切换，但 Rust 缺少产品 API 与网页

`main.rs:176` 仅有 `/api`、`/api/status`、`/api/file`、DAV 路由；没有根网页及静态资源、`/api/setup`、session、accounts、buckets、files、directories、copy/move、下载设置和下载链接端点。

原生 `ui/app.go:185` 仍先 checkSetup；`ui/api/setup.go:22–34` 请求 `/api/setup` 并验证 initialized。`ui/app.go:376–423` 仍要求初始化和登录，再读取列表。当前 Rust Router 没有这些端点，入口改为 RunRust 不等价于原生窗口可使用或本机免登录。网页同样没有可加载的 Rust 页面和完整 API。

复测条件：Actions 构建的实际无界面/原生产物启动后，打开 `/`；用真实 UI 完成免登录列表、预览、下载与上传；旧密码场景完成登录及读取。不得只查 `/api/status` 就认定产品接通。

### P1：DAV 方法、目录深度与写入一致性仍不完整

- `main.rs:139–145` 除 PROPFIND/GET/HEAD/PUT 外返回 405，仍缺旧版 OPTIONS/MKCOL/COPY/MOVE/DELETE；真实客户端创建目录、复制、移动和删除没有兼容实现。
- PROPFIND 将所有非 0 深度当作一级；没有 Infinity 递归或明确错误，也不解析属性请求。根目录 href 由 `/dav/` 加目录斜杠生成，得到 `/dav//`。枚举时 metadata 失败的项被静默跳过，应以完整项目清单验证，而非只判断 XML 中有一个文件名。
- 写入未实现 If-Match/If-None-Match 条件、提交版本冲突、重试幂等、持久提交日志和崩溃恢复。随机临时文件创建在目标可枚举目录里，PROPFIND 不排除它，已知名称的 DAV GET 也未屏蔽它；未提交数据可暴露给其他请求。
- NamedTempFile 的 Drop 可处理正常销毁，但进程强制终止时不会执行析构；启动没有扫描与恢复残留文件。sync_all 文件并不等于目录发布事务已有耐久性证据。

最小回归：Depth:0/1/Infinity 与非法 Depth；10,000 项目录准确计数；特殊字符和根 href；全部旧方法；条件覆盖冲突；上传中列目录及读临时名；强制中止后旧内容和残留清单；同目标并发、取消及重试。

### P1：预览、条件读取和边界仍未闭合

- `/api/file` 的 preview handler 不消费 disposition，所有方法均可进入 file_response，未限制为 GET/HEAD。下载按钮的 attachment 与预览 inline 尚无实际区分；没有文本长度限制。
- MIME 只按扩展名推断，缺少 manifest 的原格式、存储载体和随机读能力判断；全部文件声明 `Accept-Ranges: bytes`。旧版 `app/file_response.go:16–25` 对 MP4 载体关闭 Range 的行为尚未迁入。
- file_response 判断 If-Range 的字符串，却没有返回对应 ETag 或 Last-Modified，也未实现原读取路径的 If-Match/If-None-Match 等条件。`bytes=0-0,2-2` 等多范围会落入数值解析错误路径，返回 416；这不是已验证的旧 Range 契约。
- 响应状态在异步任务打开实际文件之前已确定。metadata 与 open 间文件被替换、删除或截短时可能产生已经声明 200/206 的截断响应，需以实际网络流核对错误与内容一致性。
- safe_path 已拒绝 `..`，但没有限制现有 symlink/junction 解析到根外。Origin 默认仍写死 `http://127.0.0.1:8787`，正常 localhost 或改端口来源不匹配。IPv6、非回环绑定和无 Origin 挂载待验。
- 推断 text/html 等可执行 MIME 并以内联方式同源返回，没有旧响应层的 CSP 等内容约束；须验证不可信文件预览不获得文件服务同源操作能力，图片/文本/PDF/音视频范围也应明确落实。

上述均为源码推导。需要捕获普通视频与 MP4 载体的 URL、Range、206/416、Content-Range 和载荷区间，并验证关闭预览后上游传输停止，才可形成预览结论。

## 4. 桌面及启动器的新问题：由桌面步骤修复

`app/command/rust.go` 的新增路径没有沿用旧 command.Run 的生命周期和打包保证：

1. **子进程退出未监测**：cmd.Wait 仅在 defer 执行；就绪后无界面只等待父 context，Rust 崩溃不会使父进程退出或报错，原生窗口也不会得到服务失败取消。
2. **就绪误判**：waitRust 接受任何 `<500`，包括 401/403/404；没有核对服务身份、版本、PID 或刚启动子进程的存活状态。已有旧服务占端口时，新 Rust 可能已经退出，父进程仍把旧进程的响应视为新候选就绪。此情形会使“实际运行 Rust”的证据失真。
3. **地址不一致**：继承 GULUDRIVE_LISTEN，但探测和 openUI 固定 `http://127.0.0.1:8787`。改端口时探测错误端点；有旧服务时还可能连接错进程。
4. **退出不是排空**：defer 直接 Process.Kill，Rust main 没有 graceful shutdown；SIGTERM 也未像旧 Run 一样纳入 NotifyContext。写入中的退出、临时文件恢复和后台生命周期缺少证据。
5. **原生线程契约退化**：旧 command.Run 在 openUI 路径持有 runtime.LockOSThread，新 RunRust 省略；MyGo 的主线程运行要求应按原约定保留并验证。
6. **原生预览未接到交互**：PreviewURL 只在定义与单元测试中出现，未被 UI 动作调用，也没有打开浏览器的调用。编码测试验证 URL 字符串，不验证“原生打开网页预览”。
7. **二进制未打包**：默认 exec 的名称为 guludrive-service，需要 PATH；单放在 Go 可执行文件旁不保证能查到。原 release workflow 仍仅打包十二个 Go 产物，Rust workflow 只有 Linux 二进制，没有 Windows/macOS 或同包安装关系。现有启动方式变成外部二进制依赖，缺少可用候选交付。

复测应覆盖：缺少 sidecar、服务启动失败、旧服务占端口、不同端口、服务就绪后崩溃、窗口关闭及系统信号、活动上传退出；期望均有明确错误和资源回收。预览必须从真实文件选择动作打开正确网页，不以 URL helper 的单测替代。

## 5. Actions 与测试强度

集成 SHA 的以下查询结果均为 `[]`：

```text
gh run list --repo napstablook666/guludrive --commit 13fd7389addb75f3e211099cc89bf0a7af97a4b3 --limit 20 --json databaseId,workflowName,headSha,status,conclusion,url
gh run list --repo nekohy/guludrive --commit 13fd7389addb75f3e211099cc89bf0a7af97a4b3 --limit 20 --json databaseId,workflowName,headSha,status,conclusion,url
```

fork 对 `7c70148`、`968c94f` 的查询也为空；两远端同名分支引用查询无返回。没有成功运行链接和可下载同 SHA 产物。本机遵循 Actions 编译约束，没有使用本地编译替代缺失的远程证据。

`rust-service.yml` 新增的 smoke 覆盖：6 字节 PUT、局部/suffix Range、HEAD、文件/一级目录 PROPFIND、越界 416、普通文件预览 GET。脚本有 finally 终止服务。它没有验证全范围 206、空文件、XML 解析与完整目录数、特殊字符、条件请求、鉴权和来源、旧数据、1 GiB、并发/取消/中断恢复、实际 UI 或回退。测试继承环境，非独立设定旧密码升级场景。

Rust workflow 仍仅 Ubuntu fmt/test/Clippy/build/smoke，不编译 Go RunRust、MyGo 或 preview_test；原有 release 的 Web 和十二 Go 构建矩阵也没有同 SHA 结果。独立判断为：测试入口有进展，强度与运行证据不足，构建是否通过仍待 Actions。

## 6. 性能原始值与客户端结论

| 项目 | Go 原始值 | Rust 原始值 | 差值 / 波动 | 门槛 |
|---|---|---|---|---|
| 10,000 项完整 PROPFIND P95 | 待测 | 待测 | 待测 | 至少 100 次，下降 30% |
| 随机 1 MiB 首字节 P95 | 待测 | 待测 | 待测 | 至少 100 次，下降 25% |
| 1 GiB 上传，并发 1 和 4 | 待测 | 待测 | 待测 | 各至少 5 轮 |
| 1 GiB 下载，并发 1 和 4 | 待测 | 待测 | 待测 | 各至少 5 轮 |
| 有效吞吐中位数 | 待测 | 待测 | 待测 | 未饱和提升 15%；达到可用带宽 90% 时维持该水平 |
| CPU、峰值内存、临时空间 | 待测 | 待测 | 待测 | 同环境、数据和带宽下比较 |

同环境 Go/Rust 交替、冷/热缓存分组、原始 CSV/JSON 和运行链接仍未交付。不得以本地普通文件和小样本 smoke 代表云端分段性能。受控协议和性能运行：待验。真实客户端挂载、大目录、复制、取消及重试：待验。实际网页/原生窗口、密码升级、非回环边界：待验。

## 7. 回退演练与交付状态

暂无经独立验收的可用安装包，当前源码的环境变量启动方式仅是开发入口，不是替换用户环境的使用说明。缺少兼容存储实现及候选产物，本轮未切换隔离副本、未执行旧版读回，回退结论保持待验。

后续必须对同一副本记录以下过程：

1. 停旧写者，保存完整副本和旧版可读路径、密码、账户与内容记录。
2. 启动同 SHA Actions 候选，确认真实进程身份及实例锁；读回旧文件，再新建、覆盖、建目录。
3. 对另一覆盖写入执行取消/中断/重试，保留原文件，检查无重复发布与残留临时文件；干净停候选。
4. 旧版启动于候选运行后的同一副本，读回全部旧数据以及新增、覆盖、目录结果；逐项记录内容和长度。恢复升级前快照不算新增数据读回。
5. 提供命令、产物版本、运行时间、进程/锁、请求响应与差异清单；任何新增数据缺席均保持待修。

## 8. 退回责任与重新送验条件

- **服务步骤**：实现旧存储、密码、权限和单写者；补齐 API/Web 与 DAV、条件写入、恢复及内容读取能力，修复本报告第 3 节；以 Actions 真实服务测试证明。
- **桌面步骤**：修复 RunRust 生命周期、就绪及地址，恢复主线程约定，打包各平台 sidecar 并连接预览动作；按第 4 节反例验证。
- **网页步骤**：在真实兼容 API 上验证免登录、预览/下载区别、受限文本、失败状态、媒体拖动和关闭取消；服务能力缺口先由服务步骤解决。
- **基线步骤**：提供固定环境的 Go/Rust 原始值、波动和指标对照；分开报告真实客户端体验。

重新送验需要同一集成 SHA 的 Actions 成功记录、原构建矩阵及实际可下载候选、黑盒兼容结果、性能原始数据、真实客户端记录和隔离副本回退新增数据读回。需要新增远程操作时，具体依赖为推送候选分支并 dispatch 不发布的验证工作流，由持有该操作授权的责任方处理。仅增加 helper、修改路由或状态文字不构成完成条件。
