# CFdata-web (Cloudflare 优选 IP Web 控制台)

面向 **Windows 本地浏览使用** 的 Cloudflare 优选 IP 工具（同时提供 Linux 编译目标）。单二进制可执行文件，内置 Web 控制台与默认官方 IP 库，启动后自动释放可编辑的数据文件并打开本地浏览器。

## 目录结构

```text
CFdata-web/
├── main.go                     # CLI 入口、端口自动选择与自动打开浏览器
├── data/
│   ├── embed.go                # 编译内嵌与首次运行自动释放逻辑
│   ├── 官方IPv4.txt            # Cloudflare 官方 IPv4 CIDR（支持本地与 WebUI 编辑/在线更新）
│   ├── 官方IPv6.txt            # Cloudflare 官方 IPv6 CIDR（支持本地与 WebUI 编辑/在线更新）
│   ├── 自定义IP.txt            # 用户自定义 IP / CIDR（含注释模板）
│   └── locations.json          # 机场码 -> 国家/城市中文映射（311 条）
├── internal/
│   ├── config/config.go        # config.json 持久化配置管理
│   ├── ippool/ippool.go        # IPv4/IPv6 CIDR 抽样、/24 扩展、订阅拉取、文件管理
│   ├── probe/probe.go          # 阶段1端口/Trace探测 & 阶段2 多轮TLS/HTTP延迟抖动丢包测试
│   ├── speed/speed.go          # 阶段3 跳过慢启动后的持续下载测速 + 峰值测速
│   ├── notify/notify.go        # 本地导出 + Gist 上传 + TG 隐私隔离推送 + CF DNS 更新
│   └── server/server.go        # HTTP API 与 WebSocket 实时控制台服务
├── web/index.html              # 单页 Web 控制台（内嵌于可执行文件中）
├── .github/workflows/build.yml # GitHub Actions 多平台验证与编译发布工作流
└── 参考/                       # 归档的旧版源码与参考实现
```

## 快速使用（Windows）

1. 从 GitHub Actions Artifact 或 Release 下载 `cfdata-web-windows-amd64.zip` 并解压。
2. 解压目录内包含 `cfdata-web.exe` 与 `data/` 目录下的：
   - `官方IPv4.txt`
   - `官方IPv6.txt`
   - `自定义IP.txt`
   - `locations.json`
   （即使删掉或未携带外部 `data/`，程序首次启动也会自动从内置资源释放这些文件。）
3. 双击运行 `cfdata-web.exe`，程序默认监听 `127.0.0.1:8080`（若端口被占用则自动递增至 `8099`）并自动打开系统默认浏览器。

### 命令行参数

- `-port 8080`：起始监听端口（默认 `8080`）
- `-listen 127.0.0.1`：绑定地址（默认仅本机回环 `127.0.0.1`）
- `-data-dir <path>`：自定义数据、配置与导出文件目录（默认与可执行文件同目录）
- `-no-browser`：启动后不自动打开浏览器

## 核心功能

1. **三阶段 & 一键全自动优选**：
   - **一键全自动**：自动串联 `阶段1 扫描过滤 -> 阶段2 多轮精准延迟/抖动/丢包 -> 阶段3 Top-N 持续下载测速 -> 本地导出 & 远程推送`。
   - **阶段 1（扫描）**：支持 `官方IPv4.txt`、`官方IPv6.txt`、`自定义IP.txt`、混合模式与远程订阅 URL（如 `revscan` 产出的 Gist Raw 链接）。按配置端口进行真实 TLS + `/cdn-cgi/trace` 探测，识别 `colo`、地区、时延并支持地区码白/黑名单过滤。
   - **阶段 2（多轮精准探测）**：对选中地区或目标 IP 执行多轮 TLS/HTTP 握手与 Trace 验证，计算真实平均延迟、抖动（Jitter）与丢包率（Loss%）。
   - **阶段 3（持续下载测速）**：按 `speedTopN` 批量或单 IP 下载测速，自动跳过前 0.5 秒慢启动阶段，记录**持续平均速率（Mbps）**与**峰值速率（Mbps）**。
2. **本地 IP 库管理（WebUI + 本地文件双向同步）**：
   - 可直接在“IP 文件”页面在线编辑 `官方IPv4.txt`、`官方IPv6.txt`、`自定义IP.txt`，或一键在线同步 Cloudflare 官方最新 CIDR 与 `locations.json`（在线失败自动保留/回退本地数据）。
3. **WebUI 配置持久化 & 外部联动（`config.json`）**：
   - **导出产物**：`best_ip.txt`、`best_detail.txt`（含地区、延迟、抖动、丢包、持续/峰值速率）、`result.csv`。
   - **GitHub Gist 上传**：支持创建新 Gist 或更新已有 `GIST_ID`，返回带版本 SHA 的快照链接与固定 Raw 链接。
   - **Telegram 隐私隔离推送**：
     - **私聊（`tgChatId`）**：发送完整测速汇总（含 Gist 快照/Raw 链接）并附带 `best_detail.txt`。
     - **频道（`tgChannelId`）与群组（`tgGroupId`）**：仅发送 `best_detail.txt` 文件，不附带 Gist 链接，避免暴露私有 Gist 地址。
   - **Cloudflare DNS 更新（可选）**：自动更新指定域名 A/AAAA 记录至 Top-N 优选 IP。

## GitHub Actions 编译

将本项目推送到 GitHub 仓库后，[`.github/workflows/build.yml`](.github/workflows/build.yml) 会在 `push`、`pull_request` 或手动触发 `workflow_dispatch` 时自动执行：

1. `go mod tidy`、`go vet ./...`、`go test -v ./...`
2. 交叉编译 `windows/amd64`（`cfdata-web.exe`）、`linux/amd64`、`linux/arm64`
3. 打包带 `data/*.txt` 与 `data/locations.json` 的发布压缩包并上传 Artifact；当推送 `v*` 标签或手动勾选 `publish_release` 时自动发布 GitHub Release。
