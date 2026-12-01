# CFdata-web (Cloudflare 优选 IP Web 控制台)

面向 **Windows 本地网络优选使用** 的 Cloudflare 优选 IP 工具（同时通过 Actions 附带提供 Linux 交叉编译包）。单可执行文件内置 Web 控制台与 Cloudflare 官方 IP 库，默认读写程序同级 `data/` 目录并在缺少文件时自动从内置资源释放，启动后自动打开本机浏览器。

## 快速使用（Windows）

1. 前往 [**Releases 最新版本**](https://github.com/zaofengyue/CFdata-web/releases/latest)（当前为 [`v2.0.2`](https://github.com/zaofengyue/CFdata-web/releases/tag/v2.0.2)），下载 `cfdata-web-windows-amd64.zip` 并解压。
2. 直接双击运行 `cfdata-web.exe`：
   - 程序以**无黑框系统托盘模式**运行，默认仅监听本机回环 `127.0.0.1:8080`（端口被占用时自动顺延至 `8099`）并自动打开系统默认浏览器。
   - 右下角系统托盘图标支持**左键双击**重新打开 Web 控制台，右键菜单支持**打开控制台**、**打开数据目录**或**退出 CFdata-web**。
   - 压缩包内置的 `data/` 目录（也是默认数据目录，可通过 `-data-dir` 修改）包含以下可随时修改的数据文件，后续运行生成的 `config.json` 与导出文件也会保存在此目录中（根目录只保留 `cfdata-web.exe`）：
     - `官方IPv4.txt`
     - `官方IPv6.txt`
     - `自定义IP.txt`
     - `locations.json`

### 命令行参数

- `-port 8080`：本地 Web 控制台起始监听端口（默认 `8080`）
- `-listen 127.0.0.1`：绑定地址（默认仅本机回环 `127.0.0.1`，保护配置隐私）
- `-data-dir <path>`：自定义数据文件、`config.json` 与导出文件存放目录（默认为程序所在目录下的 `data` 文件夹）
- `-no-browser`：启动后不自动打开浏览器

## 核心功能

1. **三阶段 & 一键全自动优选**：
   - **一键全自动**：自动串联 `Stage 1 初筛过滤 -> Stage 2 多轮握手延迟/抖动/丢包 -> Stage 3 串行独占下载测速 -> 本地导出 & 远程推送`。
   - **Stage 1（初筛扫描）**：支持 `官方IPv4.txt`、`官方IPv6.txt`、`自定义IP.txt`、远程订阅 URL（如 `revscan` 产出的 Gist Raw 链接）及文本粘贴五种数据源；按配置端口执行 TLS/HTTP + `/cdn-cgi/trace` 探测，识别机场码 `colo`、地区与延迟，支持指定机房过滤（如 `HKG,NRT,SJC`）。
   - **Stage 2（多轮精准测试）**：对选中机房或初筛优胜节点执行多轮握手（可选真实 TLS 握手）与 Trace 验证，计算平均/最小/最大延迟、抖动（Jitter）与丢包率（Loss%）。
   - **Stage 3（持续下载测速）**：按 `speedTopN` 依次单节点独占下载测速，自动跳过前 0.5 秒慢启动阶段，记录**持续平均速率（MB/s）**与**峰值速率（MB/s）**。
2. **本地 IP 库管理（WebUI + 本地文件双向同步）**：
   - 可直接在 WebUI 编辑 `官方IPv4.txt`、`官方IPv6.txt`、`自定义IP.txt`，也可一键在线同步 Cloudflare 官方最新 CIDR 与 `locations.json`（在线拉取失败时自动保留/回退本地数据），并支持对 IPv4 `/24` 子网执行测活精简。
3. **WebUI 配置持久化 & 外部联动（`config.json`）**：
   - **本地导出产物**：`best_ip.txt`、`best_detail.txt`（含地区、均速/峰值、平均延迟、抖动、丢包）与带 UTF-8 BOM 的 `result.csv`。
   - **GitHub Gist 上传**：支持创建新 Gist（自动回写 `gistId`）或增量更新已有 `gistId`，返回带版本 SHA 的快照链接与固定 Raw 链接。
   - **Telegram 隐私隔离推送**：
     - **私聊（`tgChatId`）**：发送完整测速汇总（含 Gist 快照/Raw 链接）并附带 `best_detail.txt`。
     - **频道（`tgChannelId`）与群组（`tgGroupId`）**：**仅发送 `best_detail.txt` 文件**，不发送 Gist 链接，防止私有 Gist 地址外泄。
   - **Cloudflare DNS 更新（可选）**：自动更新指定域名 Top-N A/AAAA 解析记录。

## 项目结构

```text
CFdata-web/
├── main.go                     # CLI 入口、端口自动选择与自动打开浏览器
├── tray_windows.go             # Windows 无黑框 GUI 弹窗报错与系统托盘图标/右键菜单
├── tray_other.go               # 非 Windows 平台控制台信号等待逻辑
├── data/
│   ├── embed.go                # 编译内嵌与首次运行自动释放逻辑
│   ├── 官方IPv4.txt            # Cloudflare 官方 IPv4 CIDR（支持本地与 WebUI 编辑/在线更新）
│   ├── 官方IPv6.txt            # Cloudflare 官方 IPv6 CIDR（支持本地与 WebUI 编辑/在线更新）
│   ├── 自定义IP.txt            # 用户自定义 IP / CIDR / 范围模板
│   └── locations.json          # 机场码 -> 国家/城市中文映射（311 条）
├── internal/
│   ├── config/                 # config.json 持久化配置管理与单元测试
│   ├── ippool/                 # IPv4/IPv6 CIDR 抽样、/24 扩展、订阅拉取、文件管理与单元测试
│   ├── probe/                  # Stage 1 扫描探测 & Stage 2 多轮 TLS/HTTP 延迟抖动丢包测试与单元测试
│   ├── speed/                  # Stage 3 剔除慢启动的持续下载测速 + 峰值测速
│   ├── notify/                 # 本地导出 + Gist + TG 隐私隔离推送 + CF DNS 更新与单元测试
│   └── server/                 # HTTP API 与 WebSocket 实时控制台服务
├── web/
│   ├── index.html              # 单页 Web 控制台（内嵌于可执行文件中）
│   └── icon.ico                # Windows 系统托盘图标（内嵌于可执行文件中）
└── .github/workflows/build.yml # GitHub Actions 验证与多平台编译发布工作流
```

## GitHub Actions 编译与发布

[.github/workflows/build.yml](.github/workflows/build.yml) 会在 `push`、`pull_request` 或手动触发 `workflow_dispatch` 时自动执行：

1. `go mod tidy`、`go vet ./...`、`go test -v ./...`
2. 交叉编译 `windows/amd64`（`cfdata-web.exe`）、`linux/amd64`、`linux/arm64`
3. 打包构建产物上传至 Actions Artifact；当推送 `v*` 标签或手动勾选 `publish_release` 时自动创建并上传文件到 GitHub Release。
