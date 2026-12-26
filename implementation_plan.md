# Cubby —— 六合一低占用自托管「文件 · 分享 · 笔记 · 快传」中枢 实施计划

## 目标

分享链接里只有一份文档《六大开源自托管文件与笔记项目深度解构及极致低占高性能“集大成”架构方案》（FileBrowser Quantum 单文件分享，已下载全文和 7 张配图读完）。目标是做一个**单二进制、单数据目录**的自托管服务，把以下 6 个项目的主要特色融到一个产品里，同时保证**低内存、高性能**，配色沿用 storageui 的中性灰阶体系：

| 来源项目 | 吸收的特色功能 | 不吸收 / 改进点 |
|---|---|---|
| **storageui** | 类 Finder 四视图（图标/列表/分栏/画廊）、懒加载、筛选排序、拖拽整理、多存储连接（S3/R2/MinIO/OSS/COS/B2/WebDAV）、环境变量预置 `STORAGE_N_*`、只读挂载、前端预览 PDF/DOCX/XLSX/图片/音视频/代码、明暗主题、**配色体系** | 去掉 Node SSR 运行时 |
| **memos** | Markdown 时间线笔记、`#标签`、私密/登录可见/公开三档、附件、单目录备份、MCP | 改用 trigram FTS5 做中文检索；规避 N+1 查询 |
| **dufs** | 零配置启动 `cubby serve ./dir`、路径级 ACL（`user:pass@/:rw,/dir1`）、WebDAV、curl 友好（GET/PUT/DELETE/`?zip`/`?q=`）、流式 ZIP、断点续传、Hash 口令 | — |
| **FileCodeBox** | 取件码 + 二维码快递柜、文本/文件统一、按时间/次数销毁、IP 限流防枚举、MCP 分享工具 | 恒定内存流式上传，不整文件缓冲 |
| **pingvin-share** | 正式分享链接（自定义短链/密码/次数/过期）、**反向分享收集箱**（极简投递模式）、OIDC | 所有文件访问统一收口到单一守卫，杜绝越权旁路 |
| **localsend** | 内置 LocalSend v2.2 协议：组播发现、手机用官方 App 直接空投到服务器、服务器向设备发送 | 路径严格清洗；PIN 与限流 |

另外新增一个"融合"功能：**统一收件箱（Inbox）**——收集箱投递、LocalSend 接收、访客寄件都汇总到这里，可一键归档到任意挂载目录或附加到笔记。

---

## 需要你确认的事项

> [!IMPORTANT]
> **技术栈：推荐 Go 1.26 后端 + Svelte 5 前端**（回答你"哪个更便于维护、开发、编译"）。文档推荐 Rust，但你关心后期维护、开发和编译，我在本机实测后改为推荐 Go。对比如下：
>
> | 维度 | **Go 1.26（推荐）** | Rust |
> |---|---|---|
> | 本机实测空载内存 | **11.5 MB** 工作集（net/http + 纯 Go SQLite + FTS5，Go 堆 1.2 MB） | 约 5–10 MB（文档估算，未实测） |
> | 交叉编译 linux/arm64 | **8.9 秒**，`GOOS=linux GOARCH=arm64` 一条命令，**无需 C 工具链** | 需 zig/cross 工具链；LTO 发布构建通常要数分钟 |
> | 产物体积 | 9.1 MB（含 SQLite），加上前端约 15–20 MB | 约 8–15 MB |
> | 学习/维护门槛 | 低，语法简单，memos 本身就是 Go 写的 | 高（所有权/生命周期/async） |
> | 关键库 | 标准库 http、`x/net/webdav`、minio-go、modernc SQLite、官方 MCP Go SDK | OpenDAL、dav-server，生态更全 |
> | 额外好处 | 还能编出 mips/mipsle softfloat 给老 OpenWrt 路由器用 | Rust 的 MIPS 目标已降为 Tier 3 |
>
> 结论：Go 多占约 5–10 MB 内存，换来编译快 10 倍以上、零工具链交叉编译、维护门槛低得多。对比六个项目分开部署合计 400–900 MB 的占用，这点差距可以忽略。**如果你还是想要极限内存，告诉我切换到 Rust，计划的模块划分不用改。**

> [!WARNING]
> **不进入第一版的功能**（文档里提过，但成本收益不划算，留作后续）：OneDrive/Google Drive 挂载、STREAM AEAD 加密保险箱、ClamAV 查毒钩子、Tauri 桌面托盘版、PostgreSQL 后端。S3 兼容协议已经覆盖 AWS S3 / R2 / MinIO / 阿里云 OSS / 腾讯云 COS / B2。

> [!NOTE]
> 文档里部分数据（如个别 CVE 编号、跨语言基准数字）我无法独立核实，计划**不依赖这些数字**；内存与性能目标都基于本机实测，并会在每个阶段重新实测验收。

## 待定问题

1. **项目名**：暂定 `Cubby`（"储物格/快递柜格口"），中文界面名"格子"。需要改的话告诉我。
2. **访客匿名上传默认关闭**：匿名**取件**始终可用；匿名**寄件**默认关闭，由管理员开启（开启后默认单文件 ≤ 100 MB、有效期 ≤ 1 天、匿名总配额 2 GB，均可配置）。可以吗？
3. **项目位置**：`C:\Users\T\.gemini\antigravity\scratch\cubby`（建议之后把它设为活动工作区）。
4. 本机**没有 Docker/WSL**：Linux 内存实测和 WebDAV Litmus 测试需要在你的 Linux/ARM64 机器上跑我提供的脚本；本机用 Windows 工作集 + Go 运行时指标作为替代基准。

---

## 总体架构

```mermaid
flowchart TB
  subgraph Clients["客户端"]
    B["浏览器 SPA（Svelte 5，预压缩内嵌）"]
    D["WebDAV 客户端 / curl"]
    L["官方 LocalSend App"]
    A["AI 客户端（MCP）"]
  end
  subgraph Bin["cubby 单二进制（Go）"]
    H["HTTP 路由 :8080<br/>/api /dav /mcp /p/* 静态资源"]
    LS["LocalSend 监听<br/>UDP+TCP :53317"]
    G["access.Guard<br/>唯一鉴权与路径守卫"]
    SH["分享引擎<br/>取件码/链接/收集箱"]
    MM["笔记引擎<br/>Memo + FTS5"]
    UP["上传管线<br/>tus 子集 / 流式 PUT"]
    ZP["流式 ZIP / 缩略图（信号量限流）"]
    J["后台任务<br/>过期清理/上传 GC"]
    V["vfs 抽象层"]
    DB[("SQLite WAL<br/>读池 + 单写连接")]
  end
  subgraph Storage["存储"]
    FS["本地目录（os.Root 牢笼）"]
    S3["S3 兼容（预签名直传）"]
    WD["上游 WebDAV"]
  end
  B --> H
  D --> H
  A --> H
  L <--> LS
  H --> G
  LS --> G
  G --> SH & MM & UP & ZP
  SH & MM & UP & ZP --> V
  SH & MM & G --> DB
  J --> DB & V
  V --> FS & S3 & WD
  B -. "预签名 URL 直传大文件" .-> S3
```

**核心原则**

1. **单一守卫**：handler 不能直接拿到 `vfs`。所有文件访问都通过 `access.Guard` 返回的 `Handle`，由它统一校验身份、ACL、分享有效期/次数/口令、只读属性和路径合法性。用 Go 的 `internal` 包和未导出构造函数在编译期强制这一点。
2. **恒定内存数据面**：上传、下载、ZIP、WebDAV PUT、LocalSend 接收全部用固定大小复用缓冲（`sync.Pool`，64 KB–256 KB）做流式处理；本地文件下载走 `http.ServeContent`（Linux 明文 HTTP 下会自动用 `sendfile`）；S3 默认用预签名 URL，让浏览器直连。
3. **前端完全静态化**：Vite 构建时预生成 `.br` 和 `.gz`，通过 `//go:embed` 内嵌，运行时按 `Accept-Encoding` 直接输出，零运行时压缩开销。重型预览引擎全部懒加载。
4. **单数据目录**：`data/` 下包含 `cubby.db`、`store/`（托管文件与附件）、`thumbs/`、`tmp/uploads/`、`localsend/cert.pem`。备份或迁移只需拷贝一个目录。

---

## 仓库结构

```text
cubby/
├── go.mod                     # module github.com/<you>/cubby, go 1.26
├── cmd/cubby/main.go          # CLI：serve / user / hash-password / version
├── internal/
│   ├── config/                # TOML + 环境变量 + CLI 参数合并；STORAGE_N_* 解析
│   ├── store/                 # SQLite 连接池、迁移、各表仓储
│   │   └── migrations/*.sql
│   ├── vfs/                   # 存储抽象：local / s3 / webdavc（仅 access 包可构造）
│   ├── access/                # Guard、Principal、ACL 规则解析、Handle
│   ├── auth/                  # 会话、argon2id、API Token、限流、OIDC（P3）
│   ├── share/                 # 取件码、链接、收集箱、访客寄件、过期策略
│   ├── memo/                  # 笔记、标签解析、FTS 检索
│   ├── upload/                # tus 1.0 core/creation/termination 子集
│   ├── zipstream/             # archive/zip 直写 ResponseWriter
│   ├── thumb/                 # 缩略图生成（DecodeConfig 防像素炸弹 + 信号量）
│   ├── davserver/             # x/net/webdav 适配 vfs + curl 扩展
│   ├── localsend/             # v2.2 发现/接收/发送
│   ├── mcpserver/             # 官方 go-sdk，Streamable HTTP
│   ├── jobs/                  # 定时清理
│   ├── httpapi/               # 路由、中间件（日志、恢复、CSRF、安全头、限流）
│   └── webassets/             # go:embed dist（.br/.gz），按编码分发
├── web/                       # Svelte 5 + Vite 8 + Tailwind 4
│   ├── index.html             # 应用入口（登录后的工作区）
│   ├── p.html                 # 公共入口（取件/分享/投递/公开笔记，更轻）
│   ├── scripts/compress.mjs   # Node 内置 zlib 生成 .br/.gz，并做体积预算检查
│   └── src/...
├── scripts/                   # build.ps1 / build.sh / bench.ps1 / bench.sh / litmus.sh
├── tools/loadgen/             # 纯 Go 压测器（并发大文件上传/下载、取件码枚举模拟）
├── Dockerfile                 # node 构建 → go 构建 → FROM scratch（+ CA 证书）
└── docker-compose.yml         # 含 LocalSend 所需的 network_mode: host 示例
```

---

## 后端组件设计（Go）

### 依赖清单（已核实当前最新版本）

```go
// go.mod（节选）
go 1.26

require (
    modernc.org/sqlite v1.64.0                 // 纯 Go SQLite 3.54.1，CGO_ENABLED=0，已实测 FTS5 trigram 可用
    github.com/minio/minio-go/v7 v7.4.1        // S3 兼容：S3/R2/MinIO/OSS/COS/B2，含预签名与分片
    github.com/studio-b12/gowebdav v0.13.0     // 挂载上游 WebDAV
    golang.org/x/net v0.65.0                   // webdav 服务端、ipv4 组播控制
    golang.org/x/crypto v0.62.0                // argon2id
    golang.org/x/time v0.16.0                  // rate 令牌桶
    golang.org/x/image v0.49.0                 // webp 解码、draw 缩放
    github.com/modelcontextprotocol/go-sdk v1.9.1 // MCP（P3）
    github.com/coreos/go-oidc/v3 v3.22.0       // OIDC（P3，可选）
    github.com/pelletier/go-toml/v2 v2.4.3     // 配置文件
)
```

HTTP 只用标准库 `net/http`（Go 1.22+ 的 `ServeMux` 已支持方法和路径参数），不引入 Web 框架。ZIP 用标准库 `archive/zip`（支持数据描述符和 ZIP64，可直接流式写入）。

### config —— 三层合并（CLI > 环境变量 > `cubby.toml`）

```toml
# cubby.toml 示例
listen = ":8080"
data_dir = "./data"
memory_limit = "64MiB"        # → debug.SetMemoryLimit，GC 软上限
public_url = "https://box.example.com"
preview_origin = ""           # 可选：独立预览子域名，用于不可信内容异源隔离

[guest]
upload_enabled = false
max_file_size = "100MiB"
max_expire = "24h"
quota = "2GiB"

[share]
code_length = 6               # 6 = 30 bits（默认），8 = 40 bits（长期/高敏）

[localsend]
enabled = false
alias = "Cubby"
port = 53317
pin = ""
inbox_mount = "store"
inbox_dir = "/inbox/localsend"
```

- dufs 风格快速模式：`cubby serve ./photos -a admin:pass@/:rw -a @/public`，没有配置文件时自动创建本地挂载和账号。
- storageui 风格：`STORAGE_1_NAME / _TYPE(s3|webdav|local) / _ENDPOINT / _REGION / _BUCKET / _ACCESS_KEY / _SECRET_KEY / _READ_ONLY / _PREFIX / _DIRECT(true=预签名直传)`，这类挂载在界面上标记 `env` 徽章，且不可编辑。
- 首次启动如果没有用户，在终端打印一次性管理员初始化链接（含随机 token）。

### store —— SQLite 配置与表结构

- **双连接池**：读池 `SetMaxOpenConns(4)` 并设置 `query_only=ON`；写池 `SetMaxOpenConns(1)`。写事务统一用 `BEGIN IMMEDIATE`，事务里不做任何文件或网络 I/O。
- 每条连接通过 DSN 注入：`journal_mode=WAL`、`busy_timeout=5000`、`foreign_keys=ON`、`synchronous=NORMAL`、`cache_size=-2000`（约 2 MB）、`temp_store=MEMORY`。
- 迁移文件用 `go:embed`，按 `PRAGMA user_version` 递增执行。

```sql
-- 0001_init.sql（核心表，节选）
CREATE TABLE users(
  id INTEGER PRIMARY KEY, username TEXT UNIQUE NOT NULL COLLATE NOCASE,
  password_hash TEXT, role TEXT NOT NULL CHECK(role IN('admin','user')),
  oidc_sub TEXT UNIQUE, disabled INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE sessions(token_hash BLOB PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
  expires_at INTEGER NOT NULL, ip TEXT, ua TEXT);
CREATE TABLE api_tokens(id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
  name TEXT, token_hash BLOB UNIQUE NOT NULL, scopes TEXT NOT NULL, last_used INTEGER, created_at INTEGER NOT NULL);
CREATE TABLE mounts(id TEXT PRIMARY KEY, name TEXT NOT NULL, driver TEXT NOT NULL,
  config_enc BLOB NOT NULL,            -- 密钥字段用 data_dir/secret.key 做 AES-GCM 加密
  read_only INTEGER NOT NULL DEFAULT 0, direct INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL DEFAULT 'db', sort INTEGER);
CREATE TABLE acl(user_id INTEGER REFERENCES users ON DELETE CASCADE, -- NULL = 匿名
  mount_id TEXT NOT NULL, path_prefix TEXT NOT NULL, perm INTEGER NOT NULL); -- bit: 1 读 2 写 4 删 8 分享
CREATE TABLE shares(
  id TEXT PRIMARY KEY,                 -- 128-bit 随机 token（URL 用）
  kind TEXT NOT NULL CHECK(kind IN('code','link','dropzone')),
  code TEXT UNIQUE,                    -- 规范化后的 Crockford Base32
  slug TEXT UNIQUE,                    -- 自定义短链
  owner_id INTEGER REFERENCES users ON DELETE CASCADE, -- NULL = 访客寄件
  title TEXT, text_content TEXT,
  mount_id TEXT, path TEXT,            -- 目录分享 / 收集箱落地目录
  password_hash TEXT, expires_at INTEGER, max_downloads INTEGER, downloads INTEGER NOT NULL DEFAULT 0,
  minimal INTEGER NOT NULL DEFAULT 1,  -- 收集箱极简投递模式
  revoked INTEGER NOT NULL DEFAULT 0, created_ip TEXT, created_at INTEGER NOT NULL);
CREATE TABLE share_items(id INTEGER PRIMARY KEY, share_id TEXT NOT NULL REFERENCES shares ON DELETE CASCADE,
  mount_id TEXT NOT NULL, path TEXT NOT NULL, name TEXT NOT NULL, size INTEGER, mime TEXT, managed INTEGER NOT NULL);
CREATE TABLE inbox(id INTEGER PRIMARY KEY, source TEXT NOT NULL CHECK(source IN('dropzone','localsend','guest')),
  share_id TEXT, sender TEXT, note TEXT, mount_id TEXT NOT NULL, path TEXT NOT NULL, size INTEGER,
  owner_id INTEGER, read INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE memos(id INTEGER PRIMARY KEY, uid TEXT UNIQUE NOT NULL, creator_id INTEGER NOT NULL REFERENCES users,
  content TEXT NOT NULL, visibility TEXT NOT NULL CHECK(visibility IN('private','protected','public')),
  pinned INTEGER NOT NULL DEFAULT 0, archived INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE memo_tags(memo_id INTEGER REFERENCES memos ON DELETE CASCADE, tag TEXT NOT NULL, PRIMARY KEY(memo_id, tag));
CREATE TABLE memo_attachments(memo_id INTEGER REFERENCES memos ON DELETE CASCADE, mount_id TEXT, path TEXT, name TEXT, size INTEGER, mime TEXT);
CREATE VIRTUAL TABLE memo_fts USING fts5(content, content='memos', content_rowid='id', tokenize='trigram');
-- 触发器保持 memo_fts 同步（insert/update/delete）
CREATE TABLE stars(user_id INTEGER, mount_id TEXT, path TEXT, PRIMARY KEY(user_id, mount_id, path));
CREATE TABLE recents(user_id INTEGER, mount_id TEXT, path TEXT, ts INTEGER, PRIMARY KEY(user_id, mount_id, path));
CREATE TABLE audit(id INTEGER PRIMARY KEY, ts INTEGER, user_id INTEGER, ip TEXT, action TEXT, target TEXT);
CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
```

**中文检索**：查询词 ≥ 3 个字符时走 `memo_fts MATCH`（已实测"文件快递""局域网""计算机系统"都能命中）；1–2 个字符时降级为带 `creator_id`/标签/时间范围过滤的 `LIKE`（已实测"读书"命中）。查询词统一转义成 FTS5 短语，防止语法注入。

### vfs —— 存储抽象

```go
// internal/vfs/vfs.go
type Entry struct { Name string; Size int64; ModTime time.Time; IsDir bool; Mime string; ETag string }

type FS interface {
    List(ctx context.Context, dir string, cursor string, limit int) (entries []Entry, next string, err error)
    Stat(ctx context.Context, p string) (Entry, error)
    Open(ctx context.Context, p string) (ReadSeekCloser, error)        // S3 用 Range GET 实现 Seek
    Create(ctx context.Context, p string, size int64) (io.WriteCloser, error) // 流式写；S3 用 io.Pipe + PutObject
    Mkdir(ctx context.Context, p string) error
    Remove(ctx context.Context, p string, recursive bool) error
    Rename(ctx context.Context, from, to string) error
    Copy(ctx context.Context, from, to string) error
    Caps() Caps // {Presign, ServerCopy, Rename, Thumbnails}
}
type Presigner interface {
    PresignGet(ctx context.Context, p string, ttl time.Duration, filename string) (string, error)
    PresignMultipart(ctx context.Context, p string, size int64) (*MultipartPlan, error)
}
```

- **local**：基于 `os.Root`（Go 1.24+，1.25 起补齐 MkdirAll/Rename/RemoveAll），由内核层面拒绝 `..`、绝对路径和越界符号链接，再叠加一层 `cleanRel()` 规范化（拒绝 NUL、Windows 盘符、`\`、保留名）作为双保险。目录列表用 `File.ReadDir(n)` 分批读取；1 万项以内在服务端排序，超过则分页流式返回。
- **s3**：minio-go 实现。`direct=true` 时，下载签发带 `response-content-disposition=attachment` 的预签名 GET；上传签发分片预签名 PUT（`NewMultipartUpload` + 按分片 `Presign`）。浏览器直传失败（例如桶没配 CORS）时，自动回退到服务端流式代理。
- **webdavc**：gowebdav 实现，挂载上游 WebDAV。

### access —— 唯一守卫（防越权核心）

```go
// internal/access/guard.go
type Perm uint8
const (PermRead Perm = 1 << iota; PermWrite; PermDelete; PermShare)

type Principal struct { UserID int64; Role string; ShareID string; Scopes []string; IP string }

// Handle 只能由 Guard 创建，绑定了 mount + 根路径 + 已授予的权限
type Handle struct { fs vfs.FS; mount *Mount; root string; perm Perm; ro bool }

func (g *Guard) ForUser(ctx context.Context, p Principal, mountID, path string, need Perm) (*Handle, string, error)
func (g *Guard) ForShare(ctx context.Context, shareToken, unlockCookie, itemOrSubpath string, need Perm) (*Handle, string, error)
// ForShare 依次校验：存在 → 未撤销 → 未过期 → 次数未耗尽 → 口令已解锁 → kind 允许该操作
//          （dropzone 只允许 Write，禁止 List/Read）→ 子路径未越出分享根目录
func (h *Handle) Open(ctx context.Context, rel string) (vfs.ReadSeekCloser, error) // 每次调用都会重新 clean 并检查权限位
```

- ACL 规则采用 dufs 语法：`-a user:pass@/:rw,/dir1` 会解析成 `acl` 表记录，按最长前缀匹配；管理员拥有全部权限；匿名用户由 `user_id IS NULL` 的规则描述。
- **路由穷举测试**：测试会遍历 `ServeMux` 上注册的所有路由，分别用"未登录 / 普通用户 / 错误分享 token / 已过期分享 / 收集箱 token 试图读取"发请求，断言全部返回 401/403/404。这一项是 CI 必须通过的红线（对应文档里 pingvin-share 越权漏洞的教训）。

### auth —— 会话、口令、限流

- 口令用 argon2id（m=19 MiB, t=2, p=1，OWASP 推荐值）。登录成功后发 32 字节随机会话 token，Cookie 设为 `HttpOnly; SameSite=Lax`（HTTPS 下加 `Secure`），数据库只存 SHA-256；会话在内存里有一层 LRU 缓存（上限 1024 条）。
- CSRF：用 Cookie 鉴权的写操作必须带 `X-Cubby: 1` 请求头（跨站表单无法设置自定义头）。
- API Token（`cby_` 前缀）用于 curl、WebDAV、MCP，可按作用域授权：`files:read files:write shares memos mcp`。
- 限流：`x/time/rate` 按 IP 分桶（LRU 上限 4096 个桶，内存有界），另设全局桶。取件码校验：单 IP 5 次/分钟（突发 10），全局 100 次/分钟；10 分钟内连续失败 10 次的 IP 封禁 1 小时。登录接口同样限流。

### share —— 统一分享引擎

```go
// Crockford Base32：去掉 I L O U
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func NewCode(n int) string { // crypto/rand，拒绝采样保证均匀
    b := make([]byte, n)
    for i := range b { b[i] = alphabet[randIntn(32)] }
    return string(b)
}
func Normalize(in string) string { // 输入纠错：去掉空格和 '-'，转大写；I/L→1，O→0
    r := strings.NewReplacer("-", "", " ", "", "I", "1", "L", "1", "O", "0")
    return r.Replace(strings.ToUpper(in))
}
```

| 类型 | 创建者 | 内容 | 策略 |
|---|---|---|---|
| `code` 快递柜 | 登录用户 / 访客（需开启） | 文本或文件（文件先进托管库 `store/shares/<id>/`） | 取件码（默认 6 位，显示为 `ABC-DEF`）+ 二维码；按时间或次数过期，可设为阅后即焚 |
| `link` 正式分享 | 登录用户（需要 Share 权限） | 挂载上的现有文件/目录（原地引用，不复制）或托管文件 | 128-bit token 链接或自定义短链 `/s/{slug}`；可设口令、次数、过期时间；目录分享支持只读浏览和打包下载 |
| `dropzone` 收集箱 | 登录用户 | 文件落到发起人指定的目录 | 极简模式（默认）：投递页只显示拖拽区、可选姓名和备注、提交按钮，不回显任何链接；可选单文件大小、总量、过期时间 |

- 取件码生成时检查唯一性（冲突就重新生成）；长期分享（有效期 > 7 天）自动升级为 8 位。
- 下载计数在流**成功开始传输**时原子递减（`UPDATE … SET downloads=downloads+1 WHERE downloads < max_downloads RETURNING`），防止并发超发。
- 托管文件随分享过期一起删除；原地引用的分享过期时只删记录。

### upload —— 断点续传

实现 tus 1.0 的 core + creation + termination 子集（约 300 行），前端用 `tus-js-client`，curl 也能用：

- `POST /api/uploads`（`Upload-Length`，`Upload-Metadata` 里带 target：mount+path / share / dropzone token）
- `HEAD` / `PATCH`（`Upload-Offset`，用 256 KB 缓冲直写 `data/tmp/uploads/<id>`）/ `DELETE`
- 传完后原子 `rename` 到目标位置（目标是 S3 时则流式上传过去），整个过程**内存恒定**。
- 未完成的上传 24 小时后由 jobs 自动清理。
- 小文件和 curl 场景可以直接 `PUT /dav/{mount}/path`，流式写入。

### zipstream / thumb

- `GET /api/fs/{mount}/zip?path=a&path=b`：`zip.NewWriter(w)` 直接写入 ResponseWriter；已压缩的格式（jpg/png/mp4/zip…）用 `Store`，其余用 `Deflate`。每条流只占约 1 个压缩窗口和 1 个复用缓冲，不产生临时文件，支持 ZIP64。
- 缩略图：先用 `image.DecodeConfig` 读尺寸，超过 50 MP 直接拒绝（防像素炸弹）；`semaphore(2)` 限制并发解码；用 `x/image/draw.ApproxBiLinear` 缩放到 256/512，编码为 JPEG 缓存到 `data/thumbs/<sha1(mount+path+mtime)>.jpg`。S3 挂载默认不生成缩略图，画廊直接用预签名原图配合懒加载（可配置）。

### davserver —— WebDAV + curl 友好

- 挂在 `/dav/{mount}/…`，用 `x/net/webdav.Handler` 加自定义 `FileSystem` 适配器（经过 Guard），锁用 `webdav.NewMemLS()`。
- 认证：Basic（用户名 + 口令或 API Token）。
- dufs 风格扩展：对 `GET` 请求，`?zip` 走流式打包，`?q=kw` 搜索，`?json` 返回列表 JSON；同一路径支持 `PUT`/`DELETE`/`MKCOL`/`MOVE`。

```bash
curl -T a.mp4 -u me:token https://box/dav/home/videos/a.mp4      # 上传
curl -u me:token "https://box/dav/home/videos?zip" -o videos.zip   # 打包下载
```

### memo —— 时间线笔记

- 发布时从内容中解析 `#标签`（跳过代码块），写入 `memo_tags`；附件来源可以是直接上传、从文件管理器拖入（原地引用）或收件箱条目。
- 列表用 `created_at` 游标分页，每页一次查询带出标签和附件（`json_group_array` 聚合），避免 N+1。
- 可见性：private（只有自己）/ protected（登录用户）/ public（可匿名访问 `/m/{uid}`）。
- "一键分享为取件码"：把笔记文本（及附件）生成 `code` 分享，打通 memos 与 FileCodeBox 的"文本分享"。

### mcpserver（P3）

`/mcp` 使用 Streamable HTTP，鉴权为 Bearer API Token（需要 `mcp` 作用域）。提供的工具：`search_memos`、`create_memo`、`list_files`、`read_text_file`（限 1 MB）、`share_text`、`share_file`（返回取件码和链接）、`list_inbox`。所有工具内部都经过 Guard。

### localsend（P4）

- **接收**：在 `:53317` 上用自签证书（`crypto/x509` 生成 ECDSA 证书，fingerprint 取证书 SHA-256）提供 HTTPS，实现 `register`、`info`、`prepare-upload`（PIN、自动接受或在 Web 界面确认，超时 60 秒）、`upload`（可并行，256 KB 流式写入，若对方提供了 sha256 则校验，不匹配返回 422）、`cancel`。文件名只取 `filepath.Base` 并清洗，最终落到收件箱目录，同名自动改名。
- **发现**：用 `net.ListenMulticastUDP` 加入 `224.0.0.167:53317`，启动时及每 30 秒宣告一次，收到 `announce:true` 时回 HTTP register，失败则回组播。设备表放内存，带 TTL。
- **发送**：在 Web 界面选择文件和设备后，服务端作为 HTTP 客户端依次调用 `prepare-upload` 和并行 `upload`，从 vfs 流式读取发送；进度通过 SSE（`/api/lan/events`）推给前端。
- 部署说明：Docker 里必须用 `network_mode: host`；路由器开了 AP 隔离时组播发现会失效；Windows 需要放行防火墙。

### jobs、可观测性、安全响应头

- 每分钟执行一次：清理过期分享和托管文件、过期会话、超时上传；每天执行 `PRAGMA optimize` 和 WAL checkpoint。
- `/api/admin/metrics`：RSS（Linux 读 `/proc/self/status`）、Go 堆、goroutine 数、活跃传输、数据库连接池状态，管理后台显示简易仪表。
- 全局响应头：`X-Content-Type-Options: nosniff`、`Referrer-Policy: same-origin`；应用页面带严格 CSP（`script-src 'self'`）。
- **用户内容路由**（`/api/fs/*/raw`、分享下载）：默认 `Content-Disposition: attachment`；`inline` 只对图片、音视频、PDF 这类白名单 MIME 开放，并加 `Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'`。HTML/SVG/XML 永远不会同源内联，前端只在不带 `allow-same-origin` 的 sandbox iframe 里，经 DOMPurify 清洗后以 `srcdoc` 方式渲染。配置了 `preview_origin` 时改用异源预览。MIME 由内容嗅探（`http.DetectContentType` + 扩展名白名单交叉校验）决定。

### HTTP 路由总表

| 分组 | 路由 |
|---|---|
| 认证 | `POST /api/auth/login` · `POST /api/auth/logout` · `GET /api/auth/me` · `POST /api/auth/setup` · `GET /api/auth/oidc/{login,callback}`（P3） |
| 文件 | `GET /api/mounts` · `GET /api/fs/{m}/list?path&cursor&sort` · `stat` · `raw` · `thumb` · `search` · `zip` · `POST /api/fs/{m}/{mkdir,move,copy,delete,presign}` · `PUT /api/fs/{m}/file?path` |
| 上传 | `POST /api/uploads` · `HEAD/PATCH/DELETE /api/uploads/{id}` |
| 个人 | `GET/PUT/DELETE /api/me/stars` · `GET /api/me/recents` · `GET/POST/DELETE /api/me/tokens` |
| 分享 | `GET/POST /api/shares` · `PATCH/DELETE /api/shares/{id}` · `GET /api/inbox` · `POST /api/inbox/{id}/{archive,attach}` |
| 公共 | `POST /api/public/pickup` · `GET /api/public/s/{token}` · `POST …/unlock` · `GET …/list` · `GET …/file/{item}` · `GET …/zip` · `POST /api/public/send` · `GET /api/public/d/{token}` · `POST …/submit` · `GET /api/public/memos/{uid}` |
| 笔记 | `GET/POST /api/memos` · `PATCH/DELETE /api/memos/{id}` · `GET /api/memos/tags` · `GET /api/search?q` |
| 局域网 | `GET /api/lan/devices` · `GET /api/lan/events`(SSE) · `POST /api/lan/send` · `GET/PUT /api/lan/settings` · `POST /api/lan/requests/{id}/{accept,reject}` |
| 管理 | `/api/admin/{users,mounts,acl,settings,metrics,audit}` |
| 协议 | `/dav/{m}/…` · `/mcp` · `:53317 /api/localsend/v2/*` |
| 页面 | `/`（应用）· `/c`（取件）· `/s/{token}` · `/d/{token}` · `/send` · `/m/{uid}` · `/login` → 由 `p.html` 或 `index.html` 提供 |

---

## 前端设计（Svelte 5 + Vite 8 + Tailwind CSS 4）

### 依赖（已核实版本）

- 核心：`svelte@5.63`、`vite@8.4`、`@sveltejs/vite-plugin-svelte@7.4`、`tailwindcss@4.3`、`bits-ui@2.24`（无样式的无障碍原语：Dialog、DropdownMenu、ContextMenu、Tooltip、Popover…）、`@lucide/svelte@1.96`（按需引入图标）、`svelte-sonner@1.2`（Toast）
- 懒加载：`pdfjs-dist@6.5`、`docx-preview@0.4`（+`jszip`）、**SheetJS 从官方 `cdn.sheetjs.com` tarball 安装**（npm 上的 `xlsx@0.18.5` 已停更且有已知 CVE）、`codemirror@6`（代码查看和编辑）、`marked@18` + `dompurify@3.5`（Markdown）、`mermaid@13`（只在笔记里出现 mermaid 代码块时才加载）、`qrcode-generator@2`（约 10 KB）、`tus-js-client@4.3`
- **不引入**：路由库（自写约 60 行的 history 路由）、状态库（用 runes `.svelte.ts`）、虚拟列表库（自写，支持定高行和网格，避开 Svelte 5 兼容性风险）
- 字体：Geist Sans / Geist Mono 的 latin 子集 woff2 自托管（OFL 许可）；中文回退到系统字体 `"PingFang SC","Microsoft YaHei","Noto Sans CJK SC"`

### 配色（直接沿用 storageui 的 token 体系）

```css
/* web/src/app.css —— token 名和取值与 storageui 的 globals.css 对齐 */
@import "tailwindcss";
@custom-variant dark (&:is(.dark *));

:root {
  --radius: 0.625rem;
  --background: oklch(1 0 0);
  --foreground: var(--color-neutral-800);
  --primary: var(--color-neutral-800);            --primary-foreground: var(--color-neutral-50);
  --secondary: --alpha(var(--color-black) / 4%);  --muted: --alpha(var(--color-black) / 4%);
  --muted-foreground: color-mix(in srgb, var(--color-neutral-500) 90%, var(--color-black));
  --accent: --alpha(var(--color-black) / 4%);
  --border: --alpha(var(--color-black) / 8%);     --input: --alpha(var(--color-black) / 10%);
  --ring: var(--color-neutral-400);
  --sidebar: var(--color-neutral-50);
  --sidebar-foreground: color-mix(in srgb, var(--color-neutral-800) 64%, var(--sidebar));
  --sidebar-border: --alpha(var(--color-black) / 6%);
  --surface: oklch(0.98 0 0);
  --selection: oklch(0.145 0 0);                  --selection-foreground: oklch(1 0 0);
  --info: var(--color-blue-500);  --success: var(--color-emerald-500);
  --warning: var(--color-amber-500); --destructive: var(--color-red-500);
}
.dark {
  --background: oklch(0.145 0 0);                 /* meta theme-color #09090b */
  --foreground: var(--color-neutral-100);
  --card: color-mix(in srgb, var(--background) 98%, var(--color-white));
  --primary: var(--color-neutral-100);            --primary-foreground: var(--color-neutral-800);
  --muted: --alpha(var(--color-white) / 4%);
  --border: --alpha(var(--color-white) / 6%);     --input: --alpha(var(--color-white) / 8%);
  --sidebar: color-mix(in srgb, var(--color-neutral-950) 97%, var(--color-white));
  --surface: oklch(0.2 0 0);
  --selection: oklch(0.922 0 0);                  --selection-foreground: oklch(0.205 0 0);
}
```

设计语言：**单色（中性灰）为主**，主按钮是近黑/近白反色；彩色只用于语义状态（蓝色表示进度和信息，绿色成功，琥珀警告，红色危险）和文件类型小图标。边框统一用 4–10% 透明度的黑或白，圆角 0.625rem，对话框外圈 `ring-4 ring-neutral-200/80`。主题可选亮色、暗色或跟随系统，在首屏前由内联脚本设置，避免闪烁。

### 布局（自行设计，借鉴 storageui 的侧栏结构）

```text
┌──────────────┬──────────────────────────────────────────────────────────────┐
│ ▣ Cubby   ⌘K │  home › photos › 2026            [⊞ ☰ ▥ ▦]  🔍  ⇅  ⋯  [上传] │
│              ├──────────────────────────────────────────────────────────────┤
│ [+ 新建 ▾]   │                                                              │
│  上传/笔记/   │   主视图：图标 / 列表 / 分栏 / 画廊                            │
│  取件码/收集箱│   · 框选与 Shift/Ctrl 多选 · 拖拽移动 · 右键菜单               │
│ 浏览          │   · 文件拖到侧栏"笔记"即插入附件，拖到"分享"即生成取件码        │
│  ▤ 全部文件   │                                                              │
│  ◷ 最近       │                                         ┌──────────────────┐ │
│  ☆ 收藏       │                                         │ 详情面板（可收起）│ │
│ 工作区        │                                         │ 预览/元数据/分享  │ │
│  ✎ 笔记       │                                         └──────────────────┘ │
│  ⇪ 收件箱 (3) │                                                              │
│  ⇄ 分享管理   ├──────────────────────────────────────────────────────────────┤
│  ⌁ 局域网快传 │ ⤒ 上传队列：2 个进行中 · 48 MB/s                     [展开] │
│ 存储          │                                                              │
│  ▢ home   env │                                                              │
│  ▢ r2-bkt  RO │                                                              │
│  + 添加挂载   │                                                              │
│ ⚙ 设置  ◐ 主题│                                                              │
└──────────────┴──────────────────────────────────────────────────────────────┘
```

- **侧栏**：可以折叠成图标条；挂载项上显示 `env` 和 `只读` 小徽章（和 storageui 一致）；小屏下变成抽屉（Sheet）。
- **命令面板 ⌘K**：跳转目录、搜索笔记和文件、执行"新建取件码"等动作。
- **笔记页**：顶部是编辑器（Markdown，支持粘贴图片、`#` 标签补全、可见性选择），下面是时间线卡片流，右侧是标签云和日历热力图（纯 CSS 网格）。
- **公共页面**（`p.html`，独立入口，核心包更小）：
  - `/c` **取件页**：居中显示 6 格大号分段输入框（自动纠错 I/L/O、粘贴识别 `ABC-DEF`），下面有"寄件"Tab（访客上传开启时才显示）
  - `/s/{token}` **分享页**：文件卡片或目录只读浏览、口令解锁、预览、打包下载
  - `/d/{token}` **投递页**：只有拖拽区、姓名、备注和提交，上传完成后显示"已送达"
  - 取件码结果卡片：大号等宽码 + 二维码 + 复制链接 + 剩余次数和有效期

### 预览引擎注册表（全部懒加载）

```ts
// web/src/lib/preview/registry.ts
export const viewers: Record<FileKind, () => Promise<{ default: Component }>> = {
  image: () => import("./ImageViewer.svelte"),   // 原生 <img>，支持缩放和左右切换
  video: () => import("./MediaViewer.svelte"),   // 原生 <video>，服务端支持 Range，可拖动进度
  audio: () => import("./MediaViewer.svelte"),
  pdf:   () => import("./PdfViewer.svelte"),     // pdfjs-dist + worker
  docx:  () => import("./DocxViewer.svelte"),    // docx-preview
  xlsx:  () => import("./XlsxViewer.svelte"),    // SheetJS（只读，渲染在虚拟表格里）
  text:  () => import("./CodeViewer.svelte"),    // CodeMirror 6，按语言懒加载，可编辑后保存
  markdown: () => import("./MarkdownViewer.svelte"),
  html:  () => import("./SandboxViewer.svelte"), // DOMPurify + sandbox iframe srcdoc
};
```

文件类型识别规则移植 storageui `lib/file-kind.ts` 的扩展名表（Apache-2.0，会保留署名）。

### 前端体积预算（`scripts/compress.mjs` 构建时强制检查，超标则构建失败）

| 产物 | 预算（Brotli） |
|---|---|
| 应用入口核心 JS + CSS | ≤ 90 KB |
| 公共入口（取件/投递）核心 JS + CSS | ≤ 40 KB |
| 单个懒加载预览块 | 无硬限制，统计并报告 |

---

## 性能与内存预算（Go 版，按实测基线修订）

| 场景 | 目标 | 手段 |
|---|---|---|
| 空载 RSS | **≤ 20 MB**（实测基线 11.5 MB） | 无框架、SQLite 页缓存 2 MB、会话/限流 LRU 有上限 |
| 20 路 1 GB 并发上传/下载 | **≤ 64 MB**，吞吐打满磁盘或网卡 | 256 KB 池化缓冲、`ServeContent`/sendfile、`GOMEMLIMIT=64MiB` |
| 5 路并发 10 GB 目录打包 | 每路增量 ≤ 2 MB，零临时文件 | `archive/zip` 直写 |
| 首次打开含 500 张 4K 图片的相册 | 峰值 ≤ 100 MB | 缩略图 `semaphore(2)` + 磁盘缓存 |
| 5 万条中文笔记检索 | P95 ≤ 10 ms | FTS5 trigram + 短词 LIKE 兜底 |
| 二进制 / 镜像 | ≤ 25 MB / ≤ 30 MB | `-trimpath -ldflags "-s -w"`，`FROM scratch` + CA 证书 |

---

## 分阶段交付

```mermaid
flowchart LR
  P0["P0 脚手架<br/>构建链/设计令牌"] --> P1["P1 文件核心<br/>四视图·多存储·WebDAV"]
  P1 --> P2["P2 分享<br/>取件码·链接·收集箱·收件箱"]
  P2 --> P3["P3 笔记<br/>时间线·FTS5·MCP·OIDC"]
  P3 --> P4["P4 快传与发布<br/>LocalSend·Docker·压测"]
```

每个阶段结束时我都会做一轮**自检**（构建、测试、体积预算、内存实测、浏览器截图），全部通过才进入下一阶段，并向你汇报。

**P0 · 脚手架**
- `go mod init`、目录骨架、`cmd/cubby`、`config`、`webassets`（embed + 按编码分发 + ETag + `immutable` 长缓存）
- `web/` 初始化 Vite 双入口、Tailwind token、主题切换、字体、基础 UI 组件（Button/Input/Dialog/Dropdown/ContextMenu/Tooltip/Toast/Badge/Skeleton/Sheet）
- `scripts/build.ps1`：`pnpm build` → 压缩和体积检查 → `go build`（windows/amd64、linux/amd64、linux/arm64）
- 验收：一个二进制即可打开带亮暗主题的空壳页面

**P1 · 文件核心**
- store（迁移、双连接池）、auth（初始化管理员、登录、会话、CSRF、限流）、ACL 解析、access.Guard
- vfs：local（os.Root）、s3（含预签名）、webdavc；挂载管理（数据库、`STORAGE_N_*` 环境变量、CLI 快速模式）
- 文件 API、tus 上传、流式 ZIP、缩略图、收藏和最近、WebDAV 服务端和 curl 扩展
- 前端：侧栏、面包屑、四视图（自写虚拟化）、多选、拖拽、右键菜单、上传队列面板、详情面板、全部预览器、挂载管理与 ACL 管理界面
- 验收：见下面的验证计划（P1 部分）

**P2 · 分享**
- share 引擎（三种类型）、公共 API、口令解锁 Cookie、原子计数、过期清理、访客寄件开关和配额、审计日志
- 统一收件箱（归档到目录、附加到笔记）
- 前端：分享创建对话框（取件码/链接/收集箱三个 Tab）、分享管理列表、`p.html` 下的取件/分享/投递页、二维码

**P3 · 笔记与 AI**
- memo CRUD、标签、附件、可见性、FTS5 检索、公开笔记页、"分享为取件码"
- API Token 管理、`/mcp` 七个工具、OIDC（可选，兼容 Pocket ID）
- 前端：笔记时间线、编辑器、标签和热力图、⌘K 全局搜索（笔记 + 分享 + 当前目录文件）

**P4 · 局域网快传与发布**
- LocalSend 接收、发现、发送，SSE 进度，接收确认对话框，PIN 设置
- Dockerfile、compose（host 网络示例）、Linux 压测与内存脚本、README（中/英）、systemd 单元示例
- 全面安全复查和性能回归

---

## 验证计划

### 自动化测试（每个阶段都跑）

```powershell
# 后端
cd C:\Users\T\.gemini\antigravity\scratch\cubby
gofmt -l . ; go vet ./... ; go test ./... -count=1
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
# 前端
pnpm -C web install ; pnpm -C web check   # svelte-check + tsc
pnpm -C web test                          # vitest：file-kind、取件码纠错、虚拟列表计算、路由
pnpm -C web build                         # 含 compress.mjs 体积预算，超标即失败
# 三平台产物
./scripts/build.ps1                       # windows/amd64、linux/amd64、linux/arm64（CGO_ENABLED=0）
```

重点测试用例：
- **access**：路由穷举越权测试（上文）；路径注入表驱动测试（`..`、`%2e%2e`、`/etc/passwd`、`C:\`、符号链接逃逸、NUL、超长名）
- **share**：取件码唯一性和均匀性（卡方检验）、纠错规范化、过期和次数的并发（100 个 goroutine 抢最后 1 次下载，只能成功 1 次）、口令错误时限流和封禁、收集箱 token 读取被拒绝
- **upload**：tus 中断后续传、错误 offset 返回 409、超额返回 413、上传完成原子落盘
- **zipstream**：生成后用 `archive/zip` 回读校验 CRC，并跑一个 ZIP64 用例（稀疏大文件）
- **WebDAV**：用 gowebdav 客户端在 httptest 中跑 PROPFIND/MKCOL/PUT/GET Range/MOVE/COPY/DELETE/LOCK
- **memo**：标签解析（跳过代码块）、FTS5 中文 ≥3 字命中、1–2 字走 LIKE、FTS 语法注入转义
- **localsend**：在回环地址上让我们自己的发送端和接收端互发（prepare-upload → 并行 upload → sha256 校验 → 422 分支 → cancel），以及路径清洗用例
- **MCP**：用 go-sdk 客户端调用全部工具，验证作用域和 Guard 生效

### 性能与内存验证

- `tools/loadgen`：20 路 1 GB 并发上传和下载、5 路目录打包、取件码枚举模拟（验证限流命中率）
- `scripts/bench.ps1`（本机 Windows）：采样 `WorkingSet64` 和 `/api/admin/metrics` 的 Go 堆，输出空载/负载/峰值报告
- `scripts/bench.sh`（你的 Linux/ARM64 设备）：采样 `/proc/<pid>/status` 的 VmRSS，并可选跑 `scripts/litmus.sh`（WebDAV Litmus）

### 浏览器验证（我来执行）

每个阶段用浏览器子代理跑一遍关键流程并截图，放进 walkthrough：登录 → 四视图切换 → 上传（含断点续传）→ 预览 PDF/DOCX/XLSX/视频/代码 → 生成取件码 → 无痕访问取件 → 收集箱投递 → 写笔记并搜索 → 亮暗主题对比。

### 需要你手动验证

1. 在 Windows/macOS 资源管理器中把 `http://<host>:8080/dav/<mount>` 挂载为网络驱动器
2. 用手机上的官方 LocalSend App 发现 "Cubby" 并互发文件（P4）
3. 在你的 Linux/ARM64 设备上运行 `scripts/bench.sh` 并回报 RSS
4. 配一个真实的 S3/R2 桶测试预签名直传（需要在桶上配置 CORS，我会在 README 中给出示例）

---

## 风险与对策

| 风险 | 对策 |
|---|---|
| S3 桶没配 CORS，导致浏览器直传失败 | 自动回退到服务端流式代理；挂载设置页里提供"CORS 自检"按钮和配置示例 |
| Docker bridge 网络或 AP 隔离下 LocalSend 发现失效 | 文档要求 host 网络；界面支持手动输入设备 IP（走 HTTP legacy register） |
| 纯 Go 图像解码比 libvips 慢 | 只对本地挂载生成缩略图，限流并缓存到磁盘；S3 挂载用原图懒加载 |
| SQLite 数据库放在 NFS/SMB 上会出现锁问题 | 启动时检测 `data_dir` 的文件系统类型并发出警告，文档里明确禁止 |
| 范围很大 | 严格按阶段交付，每个阶段都可独立运行和发布 |
