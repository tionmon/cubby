# Cubby 待开发特性档案（Roadmap & Backlog）

本文档记录已评估但暂缓实现的功能（保留架构设计思路，供后续版本按需排期），以及明确不纳入 Cubby 范围的功能边界，以持续守住「单二进制 · 低内存（≤64MiB）· 六合一极简工作台」的核心定位。

---

## 一、待开发功能（第二档暂缓项）

### 1. Webhook 与多渠道消息推送通知
- **目标场景**：当反向收集箱收到新投递、取件码被提取、LocalSend / 网页快传收到文件、或出现异地/暴力登录失败告警时，实时推送通知到手机或团队群。
- **支持渠道**：
  - 通用 JSON Webhook（带 HMAC-SHA256 签名头 `X-Cubby-Signature`）
  - Telegram Bot API、飞书机器人、钉钉机器人、企业微信机器人、ntfy / Bark / Gotify
- **设计要点**：
  - 新增 `webhooks` 表（`id, name, provider, endpoint_enc, secret_enc, events_json, enabled`），密钥使用现有 SQLite AES-GCM 字段加密（`db.Encrypt`）。
  - 异步有界队列（buffer 64 + 2 worker + 5s 超时 + 最多 2 次指数退避重试），严禁阻塞主业务请求。
  - 与 `fetchurl` 复用同一套 SSRF 防护策略，管理端提供「发送测试通知」按钮。

### 2. 直链访问统计与人类可读短词链接
- **目标场景**：对标 Zipline / Erugo，了解热门脚本直链与分享的访问情况，并生成比随机串更易口头传达的短词分享链接（如 `/s/calm-pine-42`）。
- **设计要点**：
  - 新增轻量 `share_access_daily` 聚合表（`share_id, day, hits, last_referer, last_ua_family`），按天聚合避免高频下载撑爆数据库（并纳入每日 90 天裁剪任务）。
  - 分享创建弹窗增加「短词别名生成」按钮，内置小型中/英文形容词+名词词表生成可读 slug（碰撞自动追加两位数字）。
  - 分享管理页展示 7 日/累计访问次数与最近来源域名。

### 3. 外接 LLM（BYOK — 自带 API Key，零内存负担）
- **目标场景**：对标 Blinko，为笔记与文本文档提供 AI 辅助整理，但不内置任何本地大模型，保证进程常驻内存无明显增长。
- **支持能力**：
  - 兼容 OpenAI Chat Completions 协议（覆盖 OpenAI / Gemini OpenAI 兼容端点 / DeepSeek / Ollama / OpenRouter）。
  - **笔记一键整理**：自动生成摘要、推荐 `#标签`、提炼待办事项。
  - **自然语言问答 / 语义检索**：可选通过外部 Embedding API 生成轻量向量存入 SQLite，或在 Top-K FTS5 候选上做轻量 Rerank / QA。
- **设计要点**：
  - 管理员/用户自带 API Key（加密存于 `settings`），默认完全关闭，关闭时零网络外联、零额外内存。

### 4. 更多协议与存储扩展（按需）
- **只读 SFTP / FTP 入口**（参考 Copyparty，面向老旧 NAS / 摄像头 / 路由器同步）。
- **WebDAV / S3 挂载定时索引同步**（当前全盘 FTS5 索引优先覆盖本地挂载，后续可为远程 S3/WebDAV 增加可选定时元数据缓存）。
- **单文件公开分享自定义过期倒计时提醒与扫码一次性登录**。

---

## 二、明确不做（防膨胀边界）

为保持 Cubby 单文件部署、秒级启动和 ~20–40 MiB 内存占用，以下重型需求明确交由专门项目处理：
- **重型 Office 在线协同编辑**（OnlyOffice / Collabora）—— 建议直接部署独立套件。
- **服务端 FFmpeg 全量视频实时转码 / HLS 切片** —— 极耗 CPU 与内存，Cubby 仅提供原生 HTTP Range 流式播放与直链视频床。
- **本地 AI 人脸识别 / 相册聚类** —— 建议交给 Immich 等专业相册系统。
- **企业级多集群分布式存储编排** —— Cubby 专注单机 / 小团队 / Homelab 极致体验。
