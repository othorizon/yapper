<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/app-icon-dark.png">
    <img src="assets/brand/app-icon-paper.png" width="120" alt="Yapper">
  </picture>
</p>
<h1 align="center">Yapper</h1>
<p align="center">
  <b>You yap. We type.</b><br>
  自托管的团队空间，用于语音、截图与录屏协作。<br>
  <a href="README.md">English</a> ·
  <a href="https://github.com/othorizon/yapper/releases">版本发布</a> ·
  <a href="docs/design/team-cloud.md">架构文档</a> ·
  <a href="scripts/macos-release/README.md">macOS 打包说明</a>
</p>

---

Yapper 把你的语音、截图和录屏整理成事项并同步到团队空间，供同事以及 Claude Code、Codex、Cursor 等 Coding Agent 直接接手。

本项目基于开源 Blurt 演进为 **Yapper 团队云端版**，包含：
- **自托管 Go + PostgreSQL 团队服务端**（`server/`）与内嵌 **Web 门户**（`web/apps/admin/`，供管理员和成员使用）
- **macOS 原生客户端**（Swift，`Yapper.app`）与 **Windows 桌面客户端**（Tauri + React，`yapper`）
- 团队统一管理的语音与 AI 服务、成员额度、云同步、项目与事项共享、Agent 指令生成，以及 **Streamable HTTP MCP**（`/mcp`）

## 核心功能

| 功能 | 快捷键（macOS / Windows） | 说明 |
|---|---|---|
| **听写** | `Fn` / `Right Alt` | 在任意应用里直接说话，自动转写、润色并输入到光标处。 |
| **截图** | `⌥A` / `Alt+Shift+A` | 框选屏幕、标注并附带语音备注，同步到团队空间。 |
| **语音备注** | `⌥V` / `Alt+Shift+V` | 快速记录一条语音备注，放入「未归类」或当前项目。 |
| **截图取字 / 截图翻译** | `⌥C`、`⌥T` / `Alt+Shift+C`、`Alt+Shift+T` | 框选图片、视频或终端里无法选中的文字，直接复制或翻译。 |
| **录屏与事项** | `⌥R` / `Alt+Shift+R` | 边操作边讲解，服务端将录屏整理成事项。 |
| **复制指令给 Agent** | `⌘↩` / `Ctrl+Enter` | 事项同步完成后，复制可直接粘贴到 Coding Agent 的执行指令。 |
| **MCP 访问** | — | 通过 MCP 让 Coding Agent 直接读取和更新事项。 |

## 项目架构

| 模块 | 路径 | 技术栈 |
|---|---|---|
| **团队服务端** | [`server/`](server/) | Go 1.24、Chi、PostgreSQL 17（`pgx`）、OIDC（PKCE）、阿里云 OSS V4 预签名、阿里云百炼（DashScope）代理、Streamable HTTP MCP |
| **Web 门户** | [`web/apps/admin/`](web/apps/admin/) | React 19 + Vite（构建后内嵌到 `blurt-server` 可执行文件中） |
| **macOS 桌面端** | [`skills/blurt/recorder/macos/`](skills/blurt/recorder/macos/) | 原生 Swift（Bundle ID `dev.easyagentteam.yapper`，使用独立的 `~/.yapper/` 目录） |
| **Windows 桌面端** | [`apps/desktop/`](apps/desktop/) + [`web/apps/desktop/`](web/apps/desktop/) | Tauri 2（Rust）+ React 19 + 共享的 [`@blurt/review`](web/packages/review/) 事项界面 |
| **共享采集与同步脚本** | [`skills/blurt/scripts/`](skills/blurt/scripts/) | 打包进桌面端的 Python 辅助脚本 |

### 团队云端工作原理
- **需登录团队账号**：桌面端需通过 OIDC SSO（loopback PKCE）登录团队服务端，成员电脑上无需填写模型 API Key、OSS 密钥，也不必下载离线模型。
- **OSS 预签名直传**：服务端签发短时效 OSS V4 预签名链接，由客户端将截图、语音和录屏附件直传阿里云 OSS，并按 `users/{user_id}/...` 隔离。
- **项目与事项共享**：项目和事项默认私有，可按成员授予「可查看」或「可编辑」权限，统一适用于 REST API、预签名下载、Agent 指令生成与 MCP。
- **语音归档**：经服务端处理的语音和转写文本会保存到团队云存储，供后续查阅与检索。
- **本地隔离**：独立使用 `dev.easyagentteam.yapper`、`yapper://` 协议以及 `~/.yapper/`、`~/Yapper/` 目录，可与上游 Blurt 无冲突共存。

详细协议与接口设计见 [docs/design/team-cloud.md](docs/design/team-cloud.md)。

## 快速开始：自托管部署服务端

### 1. 使用 Docker 镜像（GHCR）

正式发布的服务端镜像托管在 `ghcr.io/othorizon/yapper-server`：

```bash
docker pull ghcr.io/othorizon/yapper-server:latest
```

准备好 PostgreSQL 17 后启动服务：

```bash
docker run -d --name yapper-server -p 8080:8080 \
  -e PUBLIC_BASE_URL="https://yapper.yourcompany.com" \
  -e DATABASE_URL="postgres://blurt:password@postgres:5432/blurt_team?sslmode=disable" \
  -e JWT_SIGNING_KEY="请替换为长随机密钥" \
  -e ENCRYPTION_KEY="请替换为32字节加密密钥" \
  -e OIDC_ISSUER_URL="https://sso.yourcompany.com" \
  -e OIDC_CLIENT_ID="your-oidc-client-id" \
  -e OIDC_CLIENT_SECRET="your-oidc-client-secret" \
  -e INITIAL_ADMIN_EMAILS="admin@yourcompany.com" \
  -e DASHSCOPE_API_KEY="sk-..." \
  -e OSS_REGION="cn-hangzhou" \
  -e OSS_ENDPOINT="https://oss-cn-hangzhou.aliyuncs.com" \
  -e OSS_BUCKET="your-yapper-bucket" \
  -e OSS_ACCESS_KEY_ID="..." \
  -e OSS_ACCESS_KEY_SECRET="..." \
  ghcr.io/othorizon/yapper-server:latest
```

> 在你的 OIDC 服务中将回调地址配置为 `https://yapper.yourcompany.com/auth/callback`。本地开发无需 OIDC 时，可设置 `DEV_LOCAL_AUTH_ENABLED=true`。
>
> 桌面端更新从同一个 bucket 的 `<OSS_PREFIX>/releases` 读取（`OSS_PREFIX` 为空时是 `releases`）。要换前缀，设置 `OSS_RELEASES_PREFIX`。详见 [docs/design/updates.md](docs/design/updates.md)。

### 2. 本地开发启动服务端

```bash
# 启动本地 PostgreSQL 17（端口 54329）
cd server && docker compose up -d postgres

# 构建内嵌的 Web 门户
pnpm -C ../web install
pnpm -C ../web --filter @blurt/admin build
cp -r ../web/apps/admin/dist internal/webui/dist

# 运行测试并启动服务端
go test -race ./...
DEV_LOCAL_AUTH_ENABLED=true INITIAL_ADMIN_EMAILS=admin@example.com go run ./cmd/blurt-server
```

## 桌面客户端

### 下载安装包

从 [GitHub Releases](https://github.com/othorizon/yapper/releases) 下载安装包：
- **macOS（13+，Apple Silicon & Intel 通用包）**：`Yapper-<version>-<build>-universal.dmg`
- **Windows（10 / 11 x64）**：`Yapper_<version>_x64-setup.exe` 或 `.msi`

首次打开后，填入团队的**服务器地址**（如 `https://yapper.yourcompany.com`），并在浏览器中登录团队账号。

### 从源码构建

**macOS**：
```bash
scripts/macos-release/build.sh --out "$PWD/dist/macos"
```
关于本地持久签名、Apple Developer ID 公证及可选环境变量（如 `YAPPER_DEFAULT_SERVER_URL`），详见 [scripts/macos-release/README.md](scripts/macos-release/README.md)。

**Windows**：
```bash
pnpm -C web install
pnpm -C apps/desktop install
pnpm -C web --filter @blurt/overlays build
pnpm -C web --filter @blurt/desktop build
(cd crates/blurt-remote && cargo build --release --bin blurt-remote-service)
mkdir -p apps/desktop/src-tauri/binaries
cp crates/blurt-remote/target/release/blurt-remote-service.exe apps/desktop/src-tauri/binaries/
pnpm -C apps/desktop tauri build --bundles nsis,msi
```

## 接入 Coding Agent（Streamable HTTP MCP）

1. 在桌面端打开 **设置 → 账号 → MCP 访问** 并点击 **新建 MCP 令牌**（也可在 Web 门户中创建 MCP 令牌）。
2. 在你的 Agent（Claude Code、Cursor、Codex 等）中添加 Streamable HTTP MCP 配置：

```json
{
  "mcpServers": {
    "yapper": {
      "type": "http",
      "url": "https://yapper.yourcompany.com/mcp",
      "headers": {
        "Authorization": "Bearer blt_mcp_your_token_here"
      }
    }
  }
}
```

支持的 MCP 工具（均受项目与事项共享权限控制）：`list_projects`、`search_items`、`get_item`、`create_item`、`update_item`、`mark_fixed`、`bundle_items`。

## CI、端到端验证与版本发布

只改[官网](site/)的 PR 和推送会跳过 CI 和端到端验证。官网在本地测试，手动部署到 Cloudflare，详见[官网说明](site/README.md)。

[`.github/workflows/`](.github/workflows/) 下包含 4 个工作流（完整开发与发版流程见 [docs/release/workflow.md](docs/release/workflow.md)：日常在 `dev` 开发、按需手动触发测试构建，PR 合并到 `main` 后发布正式版）：

- **[`ci.yml`](.github/workflows/ci.yml)** — PR 与 `main` 自动触发，运行 Go 静态检查与 PostgreSQL 17 集成测试、服务端 Docker 镜像构建校验、前端类型检查与构建测试，以及 `tools/copy-check.py` 文案检查。
- **[`e2e.yml`](.github/workflows/e2e.yml)** — 离线端到端自动化验证，包含 3 个独立并行任务（`e2e-admin`、`e2e-windows`、`e2e-macos`），借助 [`server/cmd/ci-mock-services`](server/cmd/ci-mock-services/main.go) 在本地模拟 OSS V4、OIDC 与百炼接口，每次运行自动上传各端截图产物。
- **[`dev-build.yml`](.github/workflows/dev-build.yml)** — 手动按需触发（`gh workflow run dev-build.yml --ref dev`），用于在 `dev` 分支构建开发测试包（默认仅构建 macOS arm64 DMG Artifact，可选 Windows 或 Universal），不创建 Release 也不推送 Docker 镜像。
- **[`release.yml`](.github/workflows/release.yml)** — PR 合并到 `main` 后，推送 `v*` 标签或手动触发，构建 macOS Universal DMG、Windows NSIS/MSI 安装包及 `.sha256` 校验和并发布到 GitHub Release，同时推送服务端镜像到 `ghcr.io/othorizon/yapper-server`。
  - 可选 macOS 签名 Secrets（在 GitHub Actions Secrets 中配置）：`YAPPER_LOCAL_SIGNING_P12` + `YAPPER_LOCAL_SIGNING_PASS`（10 年本地持久签名），或 `YAPPER_APPLE_CERT_P12` + `YAPPER_APPLE_CERT_PASSWORD` + `YAPPER_SIGN_IDENTITY` + `NOTARY_*`（Apple Developer ID 与公证）。

## 开源协议与致谢

基于 Apache 2.0 协议开源，详见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
由 EasyAgentTeam 开发维护，基于开源项目 [Blurt](https://github.com/AGIHunt/blurt)（MIT 协议，原始版权与许可声明保留在 [NOTICE](NOTICE)）演进而来。
