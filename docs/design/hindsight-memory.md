# Yapper — Hindsight 企业记忆、自动热词与团队日报设计

本文档定义 Yapper Team Cloud 基于 **Hindsight**（`vectorize-io/hindsight`）构建的长期记忆、双层自动热词、团队日报预聚合、听写历史云端联动及管理端分页优化方案（关联主架构文档：[team-cloud.md](team-cloud.md)、听写与词库设计：[dictation.md](dictation.md)、文案规范：[copy.md](copy.md)）。

---

## 1. 目标与核心边界

- **化零散口述为结构化上下文**：将日常零散的语音输入（`dictation`、`voice_memo`、`recording`）与协作事项（`items`）异步整理为可跨时间线串联的个人记忆、团队协作记忆、每日工作汇总与专名热词库。
- **捕获与上屏零阻塞**：客户端快捷键录音、ASR 识别、润色与文本上屏链路保持毫秒级响应，不等待任何记忆摄取、热词挖掘或日报计算任务。
- **严格的隐私与权限隔离**：
  1. **原始音频硬隔离**：日常听写（`dictation`）的原始 `.wav` 录音与口语逐字稿**仅说话人本人可访问/回放/删除**（管理后台仅作运维审计），永不通过团队记忆或 MCP 向其他成员暴露。`voice_memo` 与 `recording` 媒体严格遵循现有的双层项目/事项共享权限（完整长录屏 `recording.mp4` 仍仅本人可见）。
  2. **听写三级隐私门控**：**全局开关 + App 黑名单事前硬拦截** → **10–15 分钟会话缓冲窗口** → **AI 工作信号脱敏提取**（仅客观工作进展/技术决策进入团队池，私人聊天与敏感内容自动丢弃）。
  3. **透明可见与随时撤回**：客户端听写历史合并本地与云端记录，清晰展示每条记录是否纳入团队动态，支持单条设为「仅自己可见」或彻底删除（同步清理云端 DB、OSS 音频并拦截/撤回 Hindsight 索引）。
- **热词零冲突演进**：个人级 + 团队共享级两层自动总结热词，与客户端现有本地词库（`vocabulary.json`）及本地纠错学习机制无冲突合并；删除墓碑优先级最高，删过永不复活。

---

## 2. 整体拓扑与 Hindsight Sidecar 部署

```mermaid
flowchart LR
    subgraph Clients["客户端 (macOS / Windows / Linux)"]
        D["听写 / 语音备注 / 录屏<br/>(App 黑名单 & 隐私打标)"]
        VH["听写历史<br/>(本地 + 云端合并 / 状态与删除)"]
        VC["本地词库 vocabulary.json<br/>(手动 + 本地学习 + 云端同步)"]
    end

    subgraph Server["Yapper Go Server (server/)"]
        PX["Proxy & Assets API<br/>(/api/v1/proxy/*, /api/v1/assets/voice/*)"]
        MW["Memory & Signal Worker<br/>(10-15m 窗口聚合 + 工作信号脱敏)"]
        VW["Vocab Miner Worker<br/>(个人 + 团队专名与同音词总结)"]
        RW["Daily Report Worker<br/>(增量汇总 + 每日归档)"]
        MCP["Streamable HTTP MCP<br/>(recall_memory / get_team_daily_report)"]
    end

    subgraph Storage["存储与记忆引擎"]
        PG[("PostgreSQL<br/>(yapper 业务库 + hindsight schema)")]
        OSS[("Alibaba Cloud OSS<br/>(users/{uid}/...)")]
        HS["Hindsight Sidecar<br/>(user_{uid} Banks + team_workspace Bank)"]
        BL["阿里云百炼 DashScope<br/>(LLM & Embedding)"]
    end

    D --> PX
    VH <--> PX
    VC <--> Server
    PX --> PG
    PX --> OSS
    MW --> PG
    MW --> BL
    MW --> HS
    VW --> PG
    VW --> BL
    RW --> PG
    RW --> HS
    MCP --> HS
    MCP --> PG
    HS --> PG
    HS --> BL
```

### 2.1 Hindsight Sidecar 运行约定（兼容 SAE 与 Docker Compose）

- **镜像与服务**：以内部 Sidecar 容器（SAE 同应用 Sidecar `127.0.0.1:8888` 或独立内网 SAE 应用）运行 `ghcr.io/vectorize-io/hindsight`，不直接暴露公网；服务端通过 `HINDSIGHT_BASE_URL` 配置连接地址。**未配置 `HINDSIGHT_BASE_URL` 或 Sidecar 不可达时优雅降级**，不影响听写、整理与协作主链路。
- **数据库复用**：生产复用现有阿里云 RDS PostgreSQL（控制台开启 `pgvector` / `vector` 插件并建独立数据库或 Schema 如 `hindsight`）；本地开发 `server/docker-compose.yml` 升级为 `pgvector/pgvector:pg17` 并提供可选 Hindsight 服务配置。
- **内部计量代理与配额核算**：
  - Yapper Go Server 提供内部 OpenAI 兼容网关（`/internal/llm/v1/chat/completions` 与 `/internal/llm/v1/embeddings`，通过内部共享令牌 `HINDSIGHT_INTERNAL_TOKEN` 鉴权）；
  - Hindsight 的 `HINDSIGHT_API_LLM_BASE_URL` / `HINDSIGHT_API_EMBEDDINGS_BASE_URL` 指向该内部网关，动态复用 Web 管理端加密存储的百炼 `provider_settings`（管理端轮换 API Key 即刻生效，无需重启或修改 SAE 环境变量）；
  - Hindsight 及后台 Worker 产生的 Token 消耗统一记入 `usage_ledger`（`job_type IN ('memory', 'vocab', 'report')`，`user_id` 允许为空或记系统归属），**单独统计系统后台开销，不扣减成员个人的日常听写/整理可用配额**。

### 2.2 Memory Bank 与 `tags` 权限映射模型

Hindsight 提供两级隔离原语：**`bank_id`**（物理分区隔离）与 **`tags`**（分区内确定性过滤标签）：

| 记忆空间 | `bank_id` | 写入时的 `tags` 规范 | 检索鉴权策略（`recall` / `reflect`） |
|---|---|---|---|
| **个人记忆库** | `user_{user_id}` | `["source:{dictation\|voice_memo\|recording\|item}", "project:{pid}"]` | 仅当认证身份 `u.UserID == user_id` 时允许调用，他人不可达。 |
| **团队协作记忆库** | `team_workspace` | • 全员公共工作动态：<br>`["visibility:team", "author:{uid}", "source:{type}"]`<br>• 共享项目上下文：<br>`["project:{project_id}", "author:{uid}", "source:{type}"]`<br>• 单独共享事项（未归属共享项目）：<br>`["item:{item_id}", "author:{uid}", "source:item"]` | 服务端先查询调用者 `u.UserID` 有权访问的 `project_ids` 与 `item_ids`，构造允许集合：<br>`tags = ["visibility:team", "project:p1", ..., "item:i1", ...]`（若调用者指定了 `project_id` 则先校验 ACL 再收窄为 `["project:{pid}"]`），并强制传 **`tags_match: "any_strict"`**（严格排除未命中标签与无标签记忆）。若指定 `member`，再叠加成员过滤条件。 |

---

## 3. 音频分流规则与听写隐私门控

### 3.1 全场景分流矩阵

| 音频/数据来源 | 产生场景 | 个人记忆库 (`user_{uid}`) | 团队记忆库 (`team_workspace`) & 团队日报 | 原始音频/视频文件访问权限 |
|---|---|---|---|---|
| **1. 日常听写 (`dictation`)**<br>全局开关**开启**且**不在黑名单 App** | 在 IDE、终端、文档、协作工具等输入框口述打字 | **进入**（保留个人完整有效语义，过滤纯语气词噪音） | **经 AI 工作信号脱敏过滤后进入**：<br>• 私人聊天、生活琐事、情绪吐槽、薪酬人事、密钥密码 → **丢弃（`filtered_non_work`）**<br>• 客观研发/产品/项目进展、技术决策、问题排查结论 → 提炼为脱敏摘要进入团队库（`visibility:team` 或关联 `project:{id}`） | **仅本人** |
| **2. 日常听写 (`dictation`)**<br>全局开关**关闭**或**命中黑名单 App** | 在微信等黑名单应用中听写，或用户关闭了团队动态开关 | **进入** | **物理跳过（`excluded`）**，不调用团队提取模型，不进团队库与日报 | **仅本人** |
| **3. 语音备注 / 录屏解说**<br>归属**共享项目**或**已共享事项** | 在团队协作项目下录制 Bug 复现、评审语音备注、共享卡片 | **进入** | **完整进入**（打 `project:{id}` 或 `item:{id}` 标签，仅对该项目/事项有 `read`/`write` 权限的成员可检索，并纳入项目日报） | **本人 + 有该项目/事项权限的成员**（仅限事项级 `.wav` 与切片 `clip.mp4`；完整原录屏仅本人可见） |
| **4. 语音备注 / 录屏解说**<br>在**未归类 (`Unassigned`)** 或**个人私有项目** | 随手录制的个人待办或未分享的私有项目记录 | **进入**（完整细节） | • 完整详情与附件不公开；<br>• **当「纳入团队动态」总开关开启时**，若属于正常业务开发工作且未标记排除，仅提炼一句客观工作动态纳入日报/公共池（私事或敏感内容自动拦截）；**若总开关关闭，则物理跳过（`excluded`）**；后续若移入共享项目，自动补齐项目级记忆索引 | **仅本人** |
| **5. 已删除记录 / 密码框输入** | 用户在历史记录删除、丢弃捕获、或焦点位于密码框 | **不进**（已入库的触发删除/重算撤回） | **不进**（已入库的触发删除/重算撤回） | 已清理 |

### 3.2 听写隐私设置与 App 黑名单

1. **云端同步的用户隐私偏好（`user_memory_prefs`）**：
   - `share_dictation_to_team BOOLEAN NOT NULL DEFAULT true`：「纳入团队动态」总开关。关闭时，**同时停止**日常听写（`dictation`）及未归类/个人私有项目的语音备注与录屏解说进入团队公共记忆池与团队日报（已显式共享的项目/事项仍严格按项目/事项 ACL 运作）。
   - `excluded_apps JSONB NOT NULL DEFAULT '[]'::jsonb`：**默认空数组 `[]`**（不预置任何应用，由用户按需自行加入），结构为 `[{"platform": "macos"|"windows"|"linux", "id": "com.tencent.xinWeChat"|"wechat.exe", "name": "微信"}]`。
2. **双入口配置体验**：
   - **设置页（设置 → 听写 / 隐私）**：提供「团队动态」总开关；开启时在下方展示「排除的应用」，默认列出本机最近听写使用过的应用（复用 macOS `AppNames` / Tauri `dictation/apps.rs` 读取图标与显示名，勾选即排除），并支持「添加应用…」从本地已安装应用中选取。
   - **听写历史页快捷操作**：在任意历史记录的操作菜单中点击「排除 [应用名]」，立即将该应用的 `bundle` / `exe` 加入黑名单。
3. **请求链路打标**：
   - 客户端发起 ASR/Polish 代理请求及 `POST /api/v1/assets/voice/finalize` 时，若当前全局开关关闭或前台应用匹配 `excluded_apps`，附带请求头 `X-Blurt-Team-Eligible: false` 与 `X-Blurt-Team-Exclude-Reason: setting_off | app_excluded`（`finalize` JSON 体同步携带 `team_eligible`、`exclude_reason`、`app_name`、`app_bundle`）。
   - 服务端一旦收到 `team_eligible = false`，直接将 `voice_assets.team_memory_status` 置为 `'excluded'`，后续团队记忆 Worker 通过 SQL `WHERE` 条件直接跳过。

### 3.3 10–15 分钟会话窗口聚合与摄取流水线

为避免单条 2–5 秒短语音碎片化导致上下文缺失及 LLM 调用浪费，服务端 `memory.Worker` 按如下节奏处理：

1. **会话切片（Episode Grouping）**：
   - 扫描 `deleted_at IS NULL AND (personal_memory_status = 'pending' OR team_memory_status = 'pending')` 的记录。
   - 按 `user_id` 将时间相邻的记录聚合成 **Episode（会话片段）**：当该用户最近一条语音距今已静默 **≥ 10 分钟**，或当前连续片段跨度已达 **15 分钟**（或累计文本达 3,000 字）时，切分封口进入消费。
2. **个人轨摄取**：
   - 过滤空文本与纯测试噪音（如单字语气词）后，拼接该 Episode 内的时间戳、前台应用名与最终文本（优先级：`corrected_text > polished_text > raw_text`），调用 Hindsight：
     `POST /v1/default/banks/user_{uid}/memories`（绑定确定性 `document_id = "ep_user_{episode_id}"`），成功后更新这批行的 `personal_memory_status = 'indexed'`、`personal_doc_id = "ep_user_{episode_id}"`。
3. **团队轨脱敏提炼与摄取**：
   - 从同一 Episode 中仅筛选 `team_memory_status = 'pending'` 的行，送入百炼结构化提取 Prompt（一次调用同时产出 **脱敏工作动态事实列表** 与 **候选专名热词**）：
     - 若判定无工作相关内容：更新各行 `team_memory_status = 'filtered_non_work'`。
     - 若提取出工作动态：将对应摘要回填至 `voice_assets.team_summary`（供用户在听写历史中透明查看），并以 `document_id = "ep_team_{episode_id}"` 写入 Hindsight `team_workspace`（附带 `visibility:team` 或匹配的共享 `project:{id}` 标签），更新 `team_memory_status = 'included'`、`team_doc_id = "ep_team_{episode_id}"`。
4. **协作事项（`items`）摄取**：
   - 当事项创建、编辑正文、变更状态（如 `in_progress`、`to_verify`、`done`）、变更项目/共享可见性或 Agent 提交 `work_meta`（PR / Commit / 修复说明）时，异步以 `document_id = "item_{item_id}"` 执行 Hindsight Upsert（利用 Hindsight 同 `document_id` 自动先删旧记忆再建新记忆的幂等特性，始终保持事项最新状态与最新可见性 `tags`）。事项软删除或丢弃时调用 `DELETE /documents/item_{item_id}`。
5. **存量数据回填边界**：
   - 迁移执行前数据库中已存在的存量 `voice_assets` 行：保留 `personal_memory_status = 'pending'`（正常回填至各自个人记忆库），但统一置 `team_memory_status = 'excluded'`、`team_exclude_reason = 'pre_feature'`，**绝不将上线前（尚无开关与 App 黑名单时）的旧听写外泄到团队库**。
   - 存量已共享的协作事项 `items` 正常回填至个人记忆库与 `team_workspace`（按现有项目/事项 ACL 打标）。

---

## 4. 听写历史多端合并、状态展示与删除联动

### 4.1 本地 + 云端双向合并
- 客户端本地 `$BLURT_HOME/dictation/history.jsonl` 的 `entry.id` 与云端 `voice_assets.take_id` 已保持 1:1 一致。
- 升级 `GET /api/v1/assets/voice`（支持 `source_type=dictation`、`cursor`/`after_updated_at` 增量同步、`include_deleted=true` 拉取删除墓碑）：
  - **本机产生的记录**：保留本地独有的精细耗时指标（`asr_ms`、`polish_ms`）与本地 `.wav` 缓存，同时合并云端同步回来的 `team_memory_status` 与 `team_summary`。
  - **其他设备产生的记录**：合并进客户端听写历史视图展示（支持复制、搜索、转为事项、保存改正，点击播放时通过短效预签名 URL 流式读取云端归档音频）。
  - **改正联动**：用户在任一设备点击「保存改正」，本地更新的同时调用 `POST /api/v1/assets/voice/finalize` 更新 `corrected_text`；若该记录此前已索引，重新触发该 Episode 的幂等 Upsert 并送入热词纠错学习。

### 4.2 团队记忆状态与单条控制
客户端听写历史列表为每条记录展示简洁的状态标识与操作：

- **仅自己可见**：未进入团队库（原因包括：黑名单应用、全局开关关闭、AI 判定为非工作对话、或用户手动排除）。
- **等待整理**：处于 10–15 分钟缓冲期内，尚未进入团队库；用户可点 **「设为仅自己可见」** 立即拦截。
- **已纳入团队动态**：已提取脱敏摘要进入团队库（详情中展示提取出的 `team_summary` 文本）；用户可点 **「从团队动态移除」**（调用 `PATCH /api/v1/assets/voice/{take_id}` 设 `team_eligible = false`，服务端重算对应 `ep_team_{episode_id}` 文档并覆盖更新或删除 Hindsight 文档，同时保留个人历史与个人记忆）。

### 4.3 删除、撤销（Undo）与本地自动清理语义

1. **手动删除与撤销窗口（客户端先隐藏、到期后再提交云端删除）**：
   - **点删除后**：本机先隐藏这条（或这批）听写记录，暂保留本地 `.wav` 录音与 `history.jsonl` 文本，弹出「撤销」提示。
   - **撤销或中途退出**：提示消失前点「撤销」即恢复显示；**若在提示消失前退出 App，也按取消删除处理**（不发送云端删除，下次启动记录仍在）。
   - **提示自然到期后**：客户端发送 `DELETE /api/v1/assets/voice/{take_id}`（批量删除发 `POST /api/v1/assets/voice/batch-delete`）。服务端确认成功后，本机再删除本地音频原件并写入本地删除记录。
   - **幂等与失败恢复**：
     - 同一 `take_id` 重复请求删除，服务端**幂等按成功处理**；
     - 请求失败时，设备端提示用户手动重试：若因断网请求未发出，直接恢复记录显示；若请求已发出后超时（服务端可能已删），保留待核对态并在下次云端同步时核对收敛。
2. **服务端清理执行**：
   - 若关联 `audio_path` / `audio_file_id`，立即删除 OSS 上的 `users/{uid}/asr-audio/.../{take_id}.wav` 对象并清理 `user_files` 记录；
   - 将 `voice_assets` 行标记为已删除墓碑：`deleted_at = now()`，清空 `raw_text`、`polished_text`、`corrected_text`、`team_summary`、`audio_path`，置 `personal_memory_status = 'deleted'`、`team_memory_status = 'excluded'`（保留 `take_id` + `deleted_at` 以便该用户的其他在线设备拉取增量墓碑后同步从本地 `history.jsonl` 删除）；
   - **记忆索引拦截与撤回**：
     - 尚处 `pending` 缓冲期的记录直接被跳过，永不进入 Hindsight、热词挖掘与日报；
     - 已处于 `indexed` / `included` 的记录，异步根据记录上的 `personal_doc_id` / `team_doc_id` 检查同批次是否还有未删条目：若无剩余条目则调用 Hindsight `DELETE /v1/default/banks/{bank}/documents/{doc_id}` 级联删除底层 Facts 与向量块；若有剩余条目则用剩余条目文本重新 Upsert 同一 `document_id`。
3. **本地到期自动清理（`retention_days`）**：
   - 客户端按 `record.dictation.retention_days` 定期清理旧本地录音/缓存时，**仅清理本地磁盘，绝不触发云端删除接口**。

---

## 5. 个人 + 团队双层自动热词系统

### 5.1 核心约束继承
严格继承 [dictation.md §Custom words](dictation.md) 的设计准则：
- **只做模型提示（Hint），不做硬替换**：词表仅用于 ASR 上下文偏置与 Polish 参考词单，`sounds_like` 仅用于提升该词在当次请求中的相关性排序。
- **严守词表容量与纯净度**：单次听写传给 Qwen3-ASR 最多 64 词（Whisper 40 词），语言标签判定继续在不含词表的独立预填上运行，杜绝词表膨胀导致中英混说误翻译。

### 5.2 自动总结来源与防污染准入闸门
后台 `vocab.Worker` 从三路信号挖掘候选词：
1. **显式与隐式纠错配对**：对比 `voice_assets` 的 `raw_text` 与 `corrected_text` / `polished_text`，以及同一会话内语音文本与紧随其后创建的 `items` 标题/正文，复用并增强发音/拼写相似度判定（辅音骨架、编辑距离、汉语近音拼音），自动提取 `term` 与误听形式 `sounds_like`（例如 `term: "Hindsight"`, `sounds_like: ["handinsight", "handsight"]`）。
2. **记忆与项目高频专名实体**：从 Hindsight 归一化的高频实体及共享 `projects` / `items` 中筛选专有名词（内部服务名、产品代号、技术库名、团队成员姓名/花名、项目缩写）。
3. **准入过滤与隐私防泄露规则**：
   - 格式校验：长度 2–30 字符，英文最多 3 个词，不含句号/逗号/问号等句中标点，剔除中英文通用基础词典词（普通动词、形容词、虚词）；
   - **个人级自动热词（`scope = 'user'`）**：从该用户自己的全量有效记录中总结。满足明确纠错证据或跨 ≥ 2 个独立会话出现后，标记为 `active`（单次低置信候选标为 `suggested`）；
   - **团队共享级热词（`scope = 'team'`）**：**严格仅从允许进入团队的数据源（`team_memory_status = 'included'` 的片段与共享 `projects`/`items`）中总结**，绝不从个人私密听写或黑名单 App 内容中提取团队词，防止通过共享词表侧面泄露私人词汇；当某专名跨 ≥ 2 位成员使用或在共享项目中高频出现时晋升为团队热词（管理员亦可在后台手动维护团队公共词表）。

### 5.3 客户端 `vocabulary.json` 无冲突合并协议

在现有 `vocabulary.json`（`schema: 2`）上兼容扩展 `source` 枚举：保留原有的 `manual`、`learned`、`project`、`default`，新增 `auto`（个人自动总结）与 `team`（团队共享热词）。

客户端定时（启动时、打开词库页时、后台每 20 分钟）与服务端 `POST /api/v1/vocab/sync` 双向同步，严格执行 **4 条无冲突合并规则**：

1. **删除/拒绝墓碑最高优先级（永不复活）**：
   - 用户在客户端删除任意自动总结词或团队热词，或拒绝待确认词时，本地置 `state = "removed"` / `"rejected"`，并同步写入服务端 `user_vocab_overrides (user_id, term_key, state = 'removed' | 'rejected')`。
   - **个人删除团队热词仅写入本人的 `user_vocab_overrides`**，本机及本人其他设备立即隐藏并不再参与听写偏置，不影响团队其他成员；后续云端再次总结出该词时遇到墓碑一律跳过。
2. **手动与本地纠错优先，支持多端漫游**：
   - 用户手动添加的词（`manual`）与本地改错学会的词（`learned`）同步至该用户的个人云端词表，换机登录自动拉取；若某词同时存在于个人 `manual`/`learned` 与 `team`/`auto`，保留 `manual`/`learned` 身份与更高排序权重。
3. **`sounds_like` 并集累加**：
   - 同一词条在本地与云端存在不同 `sounds_like` 时取去重并集（上限 8 个近音提示），`hits` 取本地增量合并值。
4. **词库 UI 分组清晰**：
   - **你的词**：手动添加、本地改错学习、个人自动总结（自动总结词带轻量来源说明，支持一键移除）；
   - **团队与项目**：团队共享热词 + 来自项目的名称与代号；
   - **内置词**：单行折叠展示，与现有设计一致。

---

## 6. 团队日报预聚合与 MCP 能力设计

### 6.1 日报预聚合引擎（`daily_reports`）
为避免 Agent 查询时临时跑向量检索导致遗漏成员或响应缓慢，服务端维护结构化日报表 `daily_reports`：

1. **汇总数据源（指定日期 `00:00–24:00`，默认团队时区 `TEAM_TIMEZONE=Asia/Shanghai`）**：
   - 当日有变更的协作事项 `items`（新建、状态流转 `in_progress` / `to_verify` / `done`、`work_meta` 中的 Commit / PR / 修复说明）；
   - 当日全员 `team_memory_status = 'included'` 的工作动态摘要。
2. **双阶段刷新**：
   - **日内增量更新（`status = 'updating'`）**：每小时（或当请求今日日报且距上次刷新 > 15 分钟且有新数据时）增量更新各成员与各项目当日进展快照，保证日内随时查询秒回；
   - **每日定稿归档（`status = 'finalized'`）**：次日 `02:00`（团队时区，可通过环境变量调整）对前一日全量记录做最终汇总，并将定稿内容以 `document_id = "daily_report:{YYYY-MM-DD}"` 写入 Hindsight `team_workspace`（`tags: ["visibility:team", "source:daily_report"]`；项目专属子报告打 `project:{id}` 标签），作为跨周/跨月回顾的高层记忆锚点。
3. **输出结构与权限裁剪**：
   - 结构包含：**核心完成与交付**、**推进中工作**、**关键技术决策与讨论**、**风险与阻塞项**、**按成员/项目明细**，每条均附带可溯源的 `[item_code]` 或时间戳引用；
   - 查询时按调用者 `u.UserID` 过滤项目专属条目：公共工作动态（`visibility:team`）与调用者有权访问的共享项目条目正常返回，未授权私有共享项目的敏感明细自动隐去。

### 6.2 Streamable HTTP MCP 新增工具（`server/internal/mcp/server.go`）

复用现有的 `/mcp` 端点与个人长效令牌鉴权（`Authorization: Bearer blt_mcp_...`），新增以下工具：

#### 1. `recall_memory` — 检索个人或团队历史记忆
- **用途**：当用户想回忆自己之前提过的某个想法/细节，或查询团队某项工作、技术方案、历史问题的来龙去脉时调用。
- **输入参数（`inputSchema`）**：
  - `query` (`string`, 必填)：自然语言检索问题或关键词。
  - `scope` (`string`, 可选，枚举 `"mine" | "team" | "all"`，默认 `"all"`）：
    - `"mine"`：仅检索调用者本人的 `user_{uid}` 个人记忆库；
    - `"team"`：仅检索 `team_workspace` 中调用者有权访问的团队与共享项目记忆；
    - `"all"`：并行检索个人库与授权团队库，去重合并后按相关性与时间返回。
  - `project_id` (`string`, 可选)：限定在某个具体项目范围内检索（校验项目读取权限）。
  - `member` (`string`, 可选)：按团队成员姓名或邮箱筛选相关公开/共享工作记忆（仅对 `team` 范围生效）。
  - `start_date` / `end_date` (`string`, 可选，`YYYY-MM-DD` 或 ISO 时间)：时间范围过滤（传入 Hindsight `occurred_start` / `occurred_end`）。
  - `mode` (`string`, 可选，枚举 `"facts" | "reflect"`，默认 `"facts"`）：
    - `"facts"`：走 Hindsight `recall` 四路混合检索，快速返回带发生时间、来源类型、成员与关联事项编码的原子事实列表；
    - `"reflect"`：走 Hindsight `reflect` 多步推理，针对复杂历史问题直接合成带证据引用的完整综述。
  - `limit` (`integer`, 可选，默认 `20`，最大 `50`）。
- 首次写入前，查询个人库或团队库会返回空的 `facts` 列表。`scope="all"` 时，如果其中一个库尚未创建，仍会返回另一个库中调用者有权读取的结果。`facts` 和 `reflect` 两种模式都遵循此规则。

#### 2. `get_team_daily_report` — 查询团队 / 项目 / 个人日报与多日汇总
- **用途**：查询某一天或某段时间（如周报）团队整体、特定项目或特定成员的工作进展总结。
- **输入参数（`inputSchema`）**：
  - `date` (`string`, 可选，`YYYY-MM-DD`，默认当天)；
  - `start_date` / `end_date` (`string`, 可选，`YYYY-MM-DD`，用于跨多日/周报汇总查询，最多跨度 31 天)；
  - `project_id` (`string`, 可选)：仅查看指定项目的进展汇总；
  - `member` (`string`, 可选)：仅查看指定成员（或 `"me"`）的工作摘要。
- **返回结果**：结构化 JSON + 渲染好的 Markdown 报告（含事项状态变更、交付 PR/Commit、口述工作动态提炼、阻塞风险及来源引用）。

#### 3. `save_memory_note` — 沉淀关键结论到记忆库（辅助闭环）
- **用途**：Agent 协助用户完成问题排查或方案讨论后，将关键结论主动存入个人记忆库或有写权限的项目记忆库。
- **输入参数**：`content` (`string`, 必填)、`scope` (`"mine" | "project"`，默认 `"mine"`)、`project_id` (`string`, 当 `scope="project"` 时必填并校验 `write` 权限)、`title` (`string`, 可选)。

---

## 7. Web 端升级（分页优化 + 团队日报 + 团队词库管理）

### 7.1 后端接口契约
1. **`GET /api/v1/admin/assets/voice`（管理员）**：
   - 查询参数：`page`（默认 `1`）、`page_size`（默认 `20`，最大 `100`）、`user_id`、`source_type`（`dictation|voice_memo|recording`）、`personal_memory_status`、`team_memory_status`、`q`（匹配原文/润色/订正文本）、`from`、`to`；
   - 默认过滤 `deleted_at IS NULL`；
   - 响应：`{"ok": true, "assets": [...], "total": 1240, "page": 1, "page_size": 20}`（附带成员 `user_email` / `user_display_name` 便于后台识别）。
2. **`GET /api/v1/admin/usage/ledger`（管理员）**：
   - 查询参数：`page`（默认 `1`）、`page_size`（默认 `20`，最大 `100`）、`user_id`、`job_type`（`asr|polish|translate|vision|organize|memory|vocab|report`）、`model`、`from`、`to`；
   - 响应：`{"ok": true, "entries": [...], "total": 5820, "page": 1, "page_size": 20}`（系统后台跑批条目 `user_id` 为空时展示为系统任务）。
3. **`GET /api/v1/reports/daily` & `POST /api/v1/reports/daily/refresh`（全员，按项目 ACL 裁剪）**：
   - 查询参数：`date`、`start_date`、`end_date`、`project_id`、`member`；与 MCP `get_team_daily_report` 共用同一份服务层实现。
4. **`GET/POST/PATCH/DELETE /api/v1/admin/vocab/team`（管理员）**：
   - 查看团队共享热词列表（含自动总结与管理员手工添加，带 `sounds_like`、出现次数、来源）、手动新增/编辑/删除团队词条。

### 7.2 Web 前端界面（`web/apps/admin`）
1. **用量流水与企业语音资产（管理员 Tab）**：
   - **状态与请求解耦**：「企业语音资产」与「模型调用流水」拆分为两个独立的数据状态/请求流，各自维护页码、每页条数（20 / 50 / 100）、加载态与筛选条件，翻页互不触发对方重刷。
   - **多维筛选栏**：支持按成员下拉筛选、按来源/任务类型筛选、按记忆索引状态筛选及关键词搜索（300 ms 防抖）。
   - **表格可读性优化**：长转写文本默认最多展示两行并省略截断，点击行或「展开」可查看完整原文、润色文本、脱敏团队摘要及关联元数据。
2. **团队日报（全员 Tab）**：
   - 支持按日期（或日期范围）、项目与成员筛选查看结构化团队日报（复用 ACL 裁剪逻辑），展示更新状态（日内更新中 / 已定稿）并支持手动触发刷新今日日报。
3. **团队词库管理（管理员 Tab）**：
   - 展示团队共享热词列表（区分自动总结与手动维护），支持搜索、新增词条（含 `sounds_like` 同音提示）、编辑与删除。

---

## 8. 数据库 Schema 迁移草案（`0003_hindsight_memory.sql`）

```sql
-- 1. 用户记忆与听写隐私偏好（含 App 黑名单）
CREATE TABLE IF NOT EXISTS user_memory_prefs (
    user_id                 UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    share_dictation_to_team BOOLEAN NOT NULL DEFAULT true,
    excluded_apps           JSONB NOT NULL DEFAULT '[]'::jsonb,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 2. 扩展 voice_assets：拆分个人/团队记忆状态、应用标识、团队脱敏摘要与软删除墓碑
ALTER TABLE voice_assets
    ADD COLUMN IF NOT EXISTS app_name               TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS app_bundle             TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS personal_memory_status TEXT NOT NULL DEFAULT 'pending'
        CHECK (personal_memory_status IN ('pending', 'processing', 'indexed', 'skipped', 'deleted', 'failed')),
    ADD COLUMN IF NOT EXISTS personal_doc_id        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_memory_status     TEXT NOT NULL DEFAULT 'pending'
        CHECK (team_memory_status IN ('pending', 'processing', 'included', 'excluded', 'filtered_non_work', 'failed')),
    ADD COLUMN IF NOT EXISTS team_exclude_reason    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_summary           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_doc_id            TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS deleted_at             TIMESTAMPTZ;

-- 存量数据安全隔离：迁移前已存在的 voice_assets 仅进入个人记忆，不外泄至团队记忆
UPDATE voice_assets
SET team_memory_status = 'excluded',
    team_exclude_reason = 'pre_feature'
WHERE team_memory_status = 'pending'
  AND team_exclude_reason = '';

CREATE INDEX IF NOT EXISTS idx_voice_assets_personal_pending
    ON voice_assets (user_id, timestamp ASC)
    WHERE deleted_at IS NULL AND personal_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_team_pending
    ON voice_assets (user_id, timestamp ASC)
    WHERE deleted_at IS NULL AND team_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_user_sync
    ON voice_assets (user_id, updated_at ASC);

-- 3. 扩展 usage_ledger：支持后台系统跑批任务计量（user_id 允许为空）
ALTER TABLE usage_ledger ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE usage_ledger DROP CONSTRAINT IF EXISTS usage_ledger_job_type_check;
ALTER TABLE usage_ledger ADD CONSTRAINT usage_ledger_job_type_check
    CHECK (job_type IN ('asr', 'polish', 'translate', 'vision', 'organize', 'memory', 'vocab', 'report'));

-- 4. 个人 + 团队双层热词表与用户级屏蔽墓碑
CREATE TABLE IF NOT EXISTS vocab_terms (
    id          TEXT PRIMARY KEY,
    scope       TEXT NOT NULL CHECK (scope IN ('user', 'team')),
    owner_id    UUID REFERENCES users(id) ON DELETE CASCADE, -- scope='user' 时非空；scope='team' 时为 NULL
    term        TEXT NOT NULL,
    term_key    TEXT NOT NULL,                               -- 规范化小写去分隔符键，用于无冲突合并对齐
    sounds_like JSONB NOT NULL DEFAULT '[]'::jsonb,
    source      TEXT NOT NULL CHECK (source IN ('manual', 'learned', 'auto', 'team')),
    state       TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'suggested')),
    hits        INT NOT NULL DEFAULT 0,
    seen        INT NOT NULL DEFAULT 1,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_vocab_terms_user_key
    ON vocab_terms (owner_id, term_key) WHERE scope = 'user';
CREATE UNIQUE INDEX IF NOT EXISTS idx_vocab_terms_team_key
    ON vocab_terms (term_key) WHERE scope = 'team';

CREATE TABLE IF NOT EXISTS user_vocab_overrides (
    user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    term_key          TEXT NOT NULL,
    term              TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('active', 'removed', 'rejected')),
    extra_sounds_like JSONB NOT NULL DEFAULT '[]'::jsonb,
    hits              INT NOT NULL DEFAULT 0,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, term_key)
);

-- 5. 团队与项目日报预聚合表
CREATE TABLE IF NOT EXISTS daily_reports (
    id            TEXT PRIMARY KEY,
    report_date   DATE NOT NULL,
    scope         TEXT NOT NULL CHECK (scope IN ('team', 'project', 'user')),
    project_id    TEXT REFERENCES projects(id) ON DELETE CASCADE,
    user_id       UUID REFERENCES users(id) ON DELETE CASCADE,
    status        TEXT NOT NULL DEFAULT 'updating' CHECK (status IN ('updating', 'finalized')),
    content_md    TEXT NOT NULL DEFAULT '',
    sections_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_refs   JSONB NOT NULL DEFAULT '[]'::jsonb,
    hindsight_doc TEXT NOT NULL DEFAULT '',
    generated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_daily_reports_unique
    ON daily_reports (report_date, scope, COALESCE(project_id, ''), COALESCE(user_id, '00000000-0000-0000-0000-000000000000'::uuid));
```

---

## 9. 拟定 UI 文案对照（遵循 [copy.md](copy.md)）

> [!IMPORTANT]
> 实际合入客户端与 Web 端代码前，所有新增/修改文案须运行 `python3 tools/copy-check.py` 并通过独立 `copy-judge` 评审流程。

| 位置 / 概念 | 中文 | English |
|---|---|---|
| 设置 → 听写：团队工作动态开关标题 | 纳入团队动态 | Share Work Activity |
| 设置 → 听写：开关说明（一句话） | 打开后，与工作相关的听写要点会汇总到团队记忆和日报，私人对话和原录音仅自己可见。 | Work-related points from your dictations are included in team memory and daily reports; personal chats and audio stay private to you. |
| 设置 → 听写：App 黑名单分组标题与按钮 | 排除的应用 · 添加应用… · 移除 | Excluded Apps · Add App… · Remove |
| 设置 → 听写：App 黑名单说明 | 在这些应用中的听写不会纳入团队动态。 | Dictations in these apps are never included in team activity. |
| 听写历史：单条快捷拉黑应用 | 排除「%@」的听写 | Exclude Dictations in %@ |
| 听写历史：团队记忆状态标签 | 仅自己可见 · 等待整理 · 已纳入团队动态 | Only visible to you · Pending · In team activity |
| 听写历史：单条团队控制操作 | 设为仅自己可见 · 从团队动态移除 | Make Private · Remove from Team Activity |
| 词库页：自动总结与团队热词分组 | 自动添加 · 团队词库 | Added Automatically · Team Words |

---

## 10. 实施交付路线图

按 **先服务端 + Web 全量闭环，再双桌面客户端统一落地** 的两阶段顺序推进：

### 阶段 A — 服务端后端全量 + Web 端（Phase 1–4 后端与管理/浏览界面）
1. **数据层与部署配置**：
   - 落地 `0003_hindsight_memory.sql`（含存量 `voice_assets` 隔离为 `pre_feature` 与 `usage_ledger.user_id` 可空）；
   - 更新 `server/docker-compose.yml`（`pgvector/pgvector:pg17` + 可选 Hindsight Sidecar 配置）及 `server/internal/config` 环境变量（`HINDSIGHT_BASE_URL`、`HINDSIGHT_INTERNAL_TOKEN`、`TEAM_TIMEZONE` 等，未配置时优雅降级）。
2. **内部计量代理、听写历史同步/删除与隐私偏好接口**：
   - 新增 `/internal/llm/v1/*` 内部 OpenAI 兼容计量代理（动态读 `provider_settings`，记 `usage_ledger` `job_type='memory'`）；
   - 升级 `GET /api/v1/assets/voice`（增量同步 + 墓碑 + 状态字段）、`PATCH /api/v1/assets/voice/{take_id}`（单条移出团队动态）、幂等 `DELETE /api/v1/assets/voice/{take_id}` 与 `POST /api/v1/assets/voice/batch-delete`（同步删 OSS + 清文本 + 触发 Hindsight 撤回/重算）；
   - 新增 `GET/PUT /api/v1/memory/prefs`（`share_dictation_to_team` 与 `excluded_apps`），并在 proxy / finalize 链路落库 `app_name` / `app_bundle` / 排除标记。
3. **Hindsight 记忆引擎、团队日报与 MCP 工具**：
   - 实现 `internal/memory`（Hindsight HTTP 客户端、10–15 分钟窗口聚合 Worker、工作信号脱敏提取、存量共享 `items` 回填与实时幂等 Upsert/Delete）；
   - 实现 `internal/reports`（`daily_reports` 日内增量更新 + 次日 `02:00` 定稿归档回写 Hindsight、ACL 裁剪查询接口 `/api/v1/reports/daily`）；
   - 在 `server/internal/mcp/server.go` 上线 `recall_memory`、`get_team_daily_report`、`save_memory_note`。
4. **双层自动热词与同步接口**：
   - 实现 `internal/vocab`（纠错与高频专名挖掘 Worker、隐私防外泄过滤、`POST /api/v1/vocab/sync` 墓碑优先无冲突合并、管理员 `/api/v1/admin/vocab/team` CRUD）。
5. **Web 端升级（`web/apps/admin`）**：
   - 用量流水与企业语音资产双表独立服务端分页、多维筛选与长文本展开；
   - 新增全员「团队日报」浏览页（按日期/项目/成员筛选，支持刷新今日）；
   - 新增管理员「团队词库管理」页（自动/手动团队热词增删改查）。

### 阶段 B — 客户端统一落地（macOS Swift + Windows/Linux Tauri）
1. **听写历史多端合并与延迟删除/Undo 联动**：
   - 合并本地 `history.jsonl` 与云端 `voice_assets`（跨设备记录可播放云端预签名音频、可改正同步）；
   - 按「先隐藏 + 撤销窗口（退出 App 视为取消）→ 到期发云端幂等 DELETE → 确认后清本地原件；失败支持重试/恢复；`retention_days` 自动清理仅清本地」实现全链路删除语义。
2. **隐私设置、App 黑名单与历史团队状态控制**：
   - 设置页「纳入团队动态」开关与「排除的应用」选择器（默认空，优先列出近期听写应用 + 添加已安装应用）；
   - 听写历史每条展示团队记忆状态与脱敏摘要，支持「排除此应用」「设为仅自己可见」「从团队动态移除」。
3. **双层自动热词无冲突同步与 UI**：
   - 打通 macOS（`DictationVocabulary.swift`）和 Windows/Linux（`dictation/words.rs`）与 `/api/v1/vocab/sync` 双向同步，词库页分组展示「你的词 / 团队与项目 / 内置词」，并完成 `copy-check.py` 与 `copy-judge` 文案评审。
