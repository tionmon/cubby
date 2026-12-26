# Cubby · 格子

> **单二进制 · 单数据目录 · 低内存高性能** 的自托管「文件 · 直链图床 · 分享快递柜 · URL 拉取 · 笔记 · 局域网快传 · AI MCP」一体中枢  
> Single-binary, single-data-directory, low-memory self-hosted hub combining **File Explorer · Direct Links & Image Bed · Shares & Pickup Codes · URL Fetch Center · Timeline Memos & FTS5 · WebDAV/curl · LocalSend v2.2 & WebDrop · `/llms.txt` & MCP**.

---

## 核心特性 / Features

### 1. 多存储类 Finder 文件管理（StorageUI 风格）
- **四视图与桌面级交互**：图标 / 虚拟列表 / 分栏（Miller Columns）/ 画廊四视图，框选与多选、拖拽移动、可折叠详情面板、空白处右键（上传 / 新建文件夹 / 新建文件 / 刷新）与文件右键能力矩阵。
- **收藏分组 & 全盘速搜**：收藏页支持自定义分组并独立展开/收起；内置 SQLite FTS5 全盘文件元数据索引，支持 `⌘K` / `Ctrl+K` 跨存储实时搜索文件与笔记。
- **回收站 & 轻量版本历史**：删除文件自动进入回收站（`/trash`，默认保留 30 天，支持一键还原或彻底清理）；文本编辑与笔记修改自动留存历史快照，支持对比与一键恢复。
- **多存储后端**：
  - 本地目录（基于 Go `os.Root` 内核级目录牢笼，防路径穿越与符号链接逃逸）
  - S3 兼容存储（AWS S3 / Cloudflare R2 / MinIO / 阿里云 OSS / 腾讯云 COS / Backblaze B2，支持预签名直传/直下与自动服务端代理回退）
  - 上游 WebDAV 挂载
  - 支持环境变量预置 `STORAGE_N_*`（界面带 `env` 只读徽章）与只读挂载。
- **全类型懒加载预览与在线编辑**：图片（缩放/旋转）、音视频（HTTP Range 拖动）、PDF（`pdfjs-dist`）、DOCX（`docx-preview`）、XLSX/CSV（SheetJS 虚拟表格）、代码在线编辑保存（CodeMirror 6）、Markdown + 按需 Mermaid、HTML/SVG（DOMPurify + 无同源权限沙箱 iframe）。

### 2. 脚本直链库 · 图床与视频床（PicGo / ShareX / Typora）
- **按文件类型自适应直链** (`/r/{token}[/{filename}]`)：同文件幂等复用直链，避免重复产生冗余分享：
  - 脚本 / 配置 / 源码（`.sh` / `.py` / `.yaml` / `.json` / `.md` 等）：以 `text/plain; charset=utf-8` 输出，方便 `curl` 与 AI Agent 直接读取。
  - HTML / SVG：强制降级为 `text/plain` 并附加沙箱 CSP，杜绝 Stored XSS。
  - 图片 / 音频 / 视频：完整支持 HTTP Range 206 流式拖动，右键一键复制 Obsidian / GitHub Markdown 嵌入代码（`![name](url)`、`<video>` / `<audio>`）。
- **内置图床接口** (`POST /api/upload/image`)：上传自动剥离 JPEG/PNG EXIF 敏感元数据，支持自定义路径前缀；「设置 → 图床接入」内置 **PicGo**、**Typora** 与 **ShareX（`.sxcu`）** 一键配置生成器。

### 3. URL 拉取中心（`/fetch`）
- **单次拉取与常驻任务管理**：提供独立拉取中心界面，支持临时一次性拉取以及长期托管的常驻同步任务。
- **灵活调度与防重探测**：
  - 支持固定间隔（Interval）与标准 5 字段 **Cron 表达式**定时拉取
  - 支持 **SHA-256 内容哈希 + `ETag` / `Last-Modified` 探测**，远端内容未变化时自动跳过写入
  - 支持失败次数上限配置与指数退避重试
- **自定义文件名与独立代理**：支持指定保存目录与自定义文件名；每个任务可单独配置 **HTTP / HTTPS / SOCKS5 代理**（代理认证信息经 AES-256-GCM 加密存储），并内置 SSRF 内网防护。

### 4. 快递柜取件码 · 正式分享 · 收集箱 · 统一收件箱
- **取件码快递柜** (`/c/{code}`)：Crockford Base32（去除易混字符 I/L/O/U 并自动纠错，默认 6 位、>7 天自动升级 8 位）、二维码、文本 Markdown 渲染与目录浏览、按时间/次数原子销毁、IP 限流与 10 次失败自动封禁 1 小时；访客寄件默认关闭，可按需开启并设限额。
- **正式分享链接** (`/s/{slug}`)：128-bit Token 或自定义短链、访问口令、下载次数、过期时间、目录只读浏览与流式打包 ZIP。
- **反向分享收集箱** (`/d/{token}`)：极简投递页，严格单向写入，绝不回显或泄露已有文件。
- **统一收件箱（Inbox）**：集中汇总收集箱投递、LocalSend 接收与访客寄件，支持分页搜索与一键归档到任意存储目录或附加到笔记。

### 5. Markdown 时间线笔记 · 中文全文检索 · AI Agent（`/llms.txt` + MCP）
- **时间线笔记**：Markdown 编辑器（剪贴板直接粘贴传图、常见编程语言代码高亮、`#标签` 自动补全、16 周纯 CSS 活动热力图、一键转取件码、私密 / 登录可见 / 公开三档权限）。
- **公开笔记直链**：公开笔记支持 `/m/{uid}`（直达渲染阅读页）与 `/m/{uid}.md`（纯文本 Markdown，便于直接投喂给 AI Agent）。
- **中文全文检索**：SQLite WAL + FTS5 trigram 中文索引（≥3 字走 FTS5，1–2 字自动降级转义 LIKE，单 SQL 聚合无 N+1）。
- **AI 友好生态**：
  - 自动在 `GET /llms.txt` 输出公开笔记与公开脚本直链目录（绝不暴露私有/加密/过期内容）
  - 内置官方 Go SDK **MCP Streamable HTTP** 端点 `/mcp`，提供 **11 个工具**：`search_memos`、`create_memo`、`list_files`、`read_text_file`、`share_text`、`share_file`、`list_inbox`、`get_direct_link`、`list_stars`、`list_memo_tags`、`search_files`。
- **单点登录与审计**：可选 OIDC 单点登录（PKCE，兼容 Pocket ID / Authentik 等），审计日志支持搜索分页与 90 天 / 10,000 条自动裁剪。

### 6. WebDAV + curl 友好（dufs 风格）
- 零配置快启：`cubby serve ./photos -a admin:pass@/:rw -a @/public`
- `/dav/{mount}/…` 完整 WebDAV 服务 + 扩展参数：`?zip` 流式打包、`?q=` 搜索、`?json` 列表、断点续传（tus 1.0 + HTTP Range）。

### 7. 双模式局域网快传（LocalSend v2.2 + 网页快传 `/drop`）
- **内置 LocalSend v2.2**：自签 ECDSA TLS `:53317` + UDP 组播发现 `224.0.0.167:53317` + 手动添加 IP（穿透 AP 隔离 / Bridge 网络），手机直接用官方 LocalSend App 空投到 Cubby 收件箱，支持 PIN、Web 确认弹窗、SHA-256 校验与 SSE 实时进度。
- **免安装网页快传（PairDrop 风格）**：打开 `/drop`（或工作台 `/lan` 选项卡）即可在同一局域网或自定义房间码内互传文件与文本；采用 SSE + HTTP 流式中继，**无需安装 App、无需 HTTPS / WebRTC**，纯 HTTP 局域网开箱即用。

---

## 快速开始 / Quick Start

### 1. 零配置快速启动（dufs 风格）

```bash
# 挂载 ./photos，创建管理员 admin:secret，并允许匿名只读访问 /public
./cubby serve ./photos -a admin:secret@/:rw -a @/public
```

### 2. 标准启动（首次初始化）

```bash
./cubby serve --listen :8080 --data-dir ./data
```

首次启动且数据库无用户时，终端会打印一次性管理员初始化链接：
`http://localhost:8080/login?setup=<token>`

### 3. Docker Compose（含 LocalSend 支持）

```bash
docker compose up -d
```

> **LocalSend 网络提示**：组播发现需要 `network_mode: host`（Linux）。如路由器开启 AP 隔离或使用 bridge 网络，可在「局域网快传」界面手动输入手机/电脑 IP 进行配对，或直接使用 `/drop` 免安装网页快传。

---

## 常用客户端接入

### curl / WebDAV

```bash
# 上传文件（支持用户名+密码或 API Token cby_...）
curl -T video.mp4 -u admin:cby_YOUR_TOKEN http://localhost:8080/dav/home/video.mp4

# 流式打包下载整个目录（零临时文件）
curl -u admin:cby_YOUR_TOKEN "http://localhost:8080/dav/home/photos?zip" -o photos.zip

# 搜索目录
curl -u admin:cby_YOUR_TOKEN "http://localhost:8080/dav/home/?q=report"
```

在 Windows / macOS 中可直接将 `http://<host>:8080/dav/<mount>` 挂载为网络驱动器。

### 图床上传（PicGo / Typora / ShareX / curl）

在「设置 → 图床接入」可直接复制完整配置或下载 ShareX `.sxcu` 文件；亦可用 `curl` 直接调用：

```bash
curl -X POST http://localhost:8080/api/upload/image \
  -H "Authorization: Bearer cby_YOUR_TOKEN" \
  -F "file=@screenshot.png"
```

返回 JSON 包含图片直链 `url`、Markdown 语法 `markdown` 与尺寸信息（支持参数 `strip_exif=true` 与 `prefix=images`）。

### MCP AI 客户端配置

在「设置 → API Token / MCP」生成带 `mcp` 作用域的 Token（`cby_...`），配置 Streamable HTTP 端点：

```json
{
  "mcpServers": {
    "cubby": {
      "url": "http://localhost:8080/mcp",
      "headers": {
        "Authorization": "Bearer cby_YOUR_TOKEN"
      }
    }
  }
}
```

### S3 / Cloudflare R2 预签名直传 CORS 配置示例

如果为 S3/R2 挂载开启 `direct = true`，请在存储桶配置如下 CORS 规则（未配置时 Cubby 会自动回退到服务端流式代理）：

```json
[
  {
    "AllowedOrigins": ["https://box.example.com"],
    "AllowedMethods": ["GET", "PUT", "HEAD"],
    "AllowedHeaders": ["*"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3600
  }
]
```

---

## 单数据目录与备份

所有持久化状态均集中在 `data/` 目录中（**切勿将 `data/` 放在 NFS/SMB 网络文件系统上**，以免 SQLite WAL 锁异常）：

```text
data/
├── cubby.db          # SQLite WAL 数据库（元数据/笔记/FTS5 索引/ACL/分享/拉取任务/审计）
├── secret.key        # AES-256-GCM 密钥（加密数据库中的存储凭证、OIDC 与代理密钥）
├── store/            # 托管文件、附件、收件箱、回收站与版本快照
├── thumbs/           # 缩略图磁盘缓存
├── tmp/uploads/      # tus 断点续传临时分片（24h 自动 GC）
└── localsend/        # LocalSend 自签 ECDSA 证书
```

---

## 构建与测试

环境要求：Go `1.26+`、Node.js `22+`、`pnpm 10+`。

```bash
# 1. 构建前端（含 Brotli/Gzip 预压缩与体积预算检查）并交叉编译 linux/amd64、linux/arm64、windows/amd64
./scripts/build.sh

# 2. 运行全套后端（含竞态检测）与前端测试
go vet ./... && go test -race ./... -count=1
pnpm -C web check && pnpm -C web test

# 3. 运行 Linux 内存（VmRSS / VmHWM）与并发吞吐基准
./scripts/bench.sh

# 4. 运行 WebDAV Litmus 兼容性测试（需安装 litmus）
./scripts/litmus.sh http://127.0.0.1:8080/dav/home/ admin adminpass
```

---

## 路线图与架构文档

- 架构与实现设计：[implementation_plan.md](./implementation_plan.md)
- 后续待开发特性与边界说明：[BACKLOG.md](./BACKLOG.md)
