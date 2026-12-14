# GuluDrive 原生窗口与 WebDAV 挂载步骤记录

## 当前候选

本分支当前 HEAD 为 `acea21a923ee40f365274411b1021fcaea5753fdc`，包含 `968c94f` 的桌面与无界面入口路由：

- `cmd/guludrive/main.go` 通过 `command.RunRust` 启动 Actions 构建的 Rust 服务。
- `ui/cmd/desktop/main.go` 通过同一入口启动 Rust 服务，再将原生窗口指向 `http://127.0.0.1:8787`。
- `app/command/rust.go` 默认设置回环监听和 `data` 数据目录，等待 `/api/status` 就绪，并在退出时结束子进程。
- `ui/preview.go` 生成 `/api/file?path=...&disposition=inline` 预览地址，路径以查询参数编码，覆盖 Unicode、空格和斜杠。

这些代码已在历史提交 `968c94f` 中进入当前分支；本步骤没有重复改写服务或网页契约。

## 已检查

- `git status --short --branch`：开始时工作区干净。
- `git diff --check`：通过。
- 已阅读入口、Rust 启动包装和 `PreviewURL` 测试；入口保留原有 `-help`、`-version` 命令形态，目标平台入口文件仍保留。
- 已确认桌面入口与无界面入口共享同一个 loopback 服务地址和生命周期，不会启动第二个 Go 文件服务。

## 尚未形成的运行证据

仓库约束要求编译、构建及需要编译的测试通过 GitHub Actions。本步骤当前没有同 SHA 的 Actions 构建产物、运行中的 Rust 服务或可用的 Kettu 浏览器连接，因此未在本机冒充执行以下验证：

- Actions 产物启动、无界面本机直达、已设密码升级、修改设置和 WebDAV 地址。
- 原生窗口跳转到指定文件网页预览的端到端打开。
- 真实 WebDAV 客户端挂载、浏览、复制大文件、取消/重试、覆盖、改名、跨段读取和非 ASCII 路径。

因此客户端名称、凭据提示、故障恢复、实际平台与性能结果仍需独立验收步骤使用同 SHA Actions 产物补齐。测试必须使用独立端口和数据目录，且不得让旧 Go 服务与 Rust 服务同时写同一份数据；结束时清理本步骤启动的进程。

## 交接

交给独立验收：先取得同 SHA Actions 产物，再按上述清单记录真实客户端、平台、端口、隔离目录、请求结果和回退读回；若启动或协议验证失败，应回退到服务兼容/性能修复，而不是将静态入口检查当作运行验收。
