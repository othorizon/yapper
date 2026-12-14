# Yapper — 全项目制记忆、自动热词、项目日报与项目全景设计

本文档定义 Yapper Team Cloud 基于 **全项目制** 与 **Hindsight**（`vectorize-io/hindsight`）构建的长期记忆、双层自动热词、项目日报、项目全景（Mental Model）、听写历史多端联动及客户端「当前项目」选择方案。

- 为什么选全项目制、放弃了什么：[ADR 0001](../adr/0001-project-centric-memory.md)
- 术语以 [GLOSSARY.md](../../GLOSSARY.md) 为准（项目、未归类、移动、当前项目、项目笔记、管理后台……）
- 关联文档：[team-cloud.md](team-cloud.md)、[dictation.md](dictation.md)、[copy.md](copy.md)

---

## 1. 核心原则

所有听写（`voice_assets`）、事项（`items`）与项目笔记（`memory_notes`）统一按 **项目（`projects`）** 分组，权限、记忆、日报与全景的边界都由项目决定。

### 1.1 三种可见性与「未归类」

| 归属 | 谁能看 | 谁能写 | 说明 |
|---|---|---|---|
| **公开项目**（`public`） | 全体成员 | 全体成员 | 可归类听写、建/改事项、写项目笔记 |
| **邀请制项目**（`invite_only`） | owner + `project_shares` 中的受邀人 | owner + `write` 受邀人 | 没有受邀人也是合法状态 |
| **私有项目**（`private`） | 仅 owner | 仅 owner | |
| **未归类**（`project_id = NULL`） | 仅本人 | 仅本人 | 不进任何项目库、日报与全景，只进个人记忆 |

- **可见性由 owner 直接选择**，不再由"有没有分享"推算（旧代码 `AddProjectShare` / `RemoveProjectShare` 改写 `visibility` 的逻辑删除）。
- `project_shares` 只在 `invite_only` 下生效；切到 `public` / `private` 时邀请记录保留但不生效，切回 `invite_only` 自动恢复。
- 修改项目名称、可见性、两个功能开关、邀请成员与删除项目仅限 owner。
- 「私有」「仅本人」都是**对其他成员**而言。管理后台可以看到全部数据（见 §1.4），成员登录团队时的存档提示会说明这一点。

### 1.2 修改可见性对已有内容的影响

可见性只改变"谁能看"，不改变数据归属，也不触发记忆、日报或全景的重算：

- **扩大可见范围**（私有/邀请制 → 公开，私有 → 邀请制）：允许，但 owner 确认前先看到"已有 N 条内容将对更多人可见"（N = 项目内已设为项目内共享的事项、笔记、日报与听写的条数）。N 为 0 时客户端直接带 `confirm: true` 重发，不弹确认。N 由 `collab.countProjectContent` 计算：已设为项目内共享的事项（`project_shared = true`）、日报、未删除的项目笔记（`memory_notes`），以及项目里将被或已被读者看到的听写（`project_memory_status` 为 `pending` / `processing` / `included`；被过滤的听写读者看不到，不计）。
- **事项默认私有，按需设为项目内共享**：归入项目的事项默认 `project_shared = false`（仅事项创建者本人可见，加上定向分享对象与管理后台，不进项目记忆库、项目日报与项目全景）。事项创建者可在桌面端与 Web 门户中选中单条或多条事项，通过右键菜单设为「项目内共享」（`POST /api/v1/items/project-share`）或取消项目内共享；将事项移到其他项目或未归类时，自动重置为私有（`project_shared = false`）。
- 新建项目时可直接选可见性（默认私有），不需要确认：新项目里还没有内容。
- 成员侧权限只有一处规则：`collab.resolveProjectPermission`（Go）与 `collab.projectPermissionSQL`（SQL，供 `ListProjects`、`ListItems`、`ListAccessibleProjectIDs` 使用）。新查询需要按项目权限过滤时用这两个，不要再写一遍。
- **缩小可见范围**（含移除受邀人）：内容留在原项目，不自动挪走。失去访问权的作者仍能在自己的听写历史/事项列表里看到这条记录，并可随时把它移到「未归类」（§3.3）。
- 团队热词每晚按当前仍公开的项目重算（§5），项目不再公开后，只来自它的词会被移除。

### 1.3 移动与删除

- 用户只有两个动作：**移动**（到另一项目或「未归类」）和 **删除**。旧的「撤回」「不纳入团队动态」「设为仅自己可见」全部取消。
- **谁能移动**：
  - 听写：只有说话人本人。目标是项目时需要该项目的写权限；移到「未归类」永远允许，不管他对原项目还有没有权限。
  - 事项：事项 owner 或所在项目的 owner。其他有写权限的人只能改内容和状态。
  - 客户端照此显示入口（#10）：听写历史的「移到项目」在登录团队后出现，列出「未归类」和有写权限的团队项目，当前所在的打勾；事项的「移到项目」只对事项 owner 或所在项目的 owner 出现。客户端同步事项时，也只在这两种情况下把项目带给服务端。
- 听写归入任何项目后，**听写原文与 `.wav` 录音依然只属于说话人本人**，其他成员看不到。进入项目记忆与项目日报的，是经过单人轻度隐私与非工作过滤后的工作内容（§3.2）。

### 1.4 管理后台与成员入口

| 入口 | 管理员的身份 |
|---|---|
| **管理后台**（Web 管理后台页面 + `/api/v1/admin/*`） | 可以查看全部数据：所有项目、日报、全景、笔记、所有成员的听写原文与录音、用量流水；可以手动刷新任何项目的日报与全景 |
| **成员入口**（macOS / Windows / Linux 客户端、Web 成员页面、`/api/v1/*` 非 admin 接口、MCP） | 和普通成员一样，按项目权限读写。管理员用自己的 MCP 令牌也只能查到自己有权限的项目 |

- 全部数据只能经 `/api/v1/admin/*` 访问；成员接口的权限判断（`ResolveProjectAccess`）不认 `role = 'admin'`。
- 这一期不记录管理员在后台查看了谁的数据；正式投产前如需要，再加查看记录表。

### 1.5 其他原则

- **捕获与上屏零阻塞**：录音、ASR、润色与上屏不等待记忆写入、热词挖掘或日报/全景计算。
- **普通操作与查询不触发生成**：客户端的移动、删除、编辑只落库并记录事件；日报与全景只由服务端定时任务、项目 owner（成员入口）或管理员（管理后台）手动刷新生成。
- **没有变化就不花钱**：定时任务只处理有新内容或待处理事件的项目（§6.1、§6.2）。

---

## 2. 整体拓扑与 Hindsight Sidecar

```mermaid
flowchart LR
    subgraph Clients["客户端 (macOS / Windows / Linux)"]
        CP["当前项目<br/>(应用指定项目 > 上次项目 > 保持不变)"]
        SW["浮窗 / 灵动岛 / 菜单栏<br/>(切换项目)"]
        VH["听写历史<br/>(移动到项目… / 删除)"]
        VC["本地词库 vocabulary.json"]
    end

    subgraph Server["Yapper Go Server (server/)"]
        PX["Proxy & Assets API<br/>(携带 project_id, 校验写权限)"]
        MW["Memory Worker<br/>(个人轨 + 项目轨轻度过滤)"]
        VW["Vocab Miner<br/>(个人 + 公开项目团队热词)"]
        RW["Report & Overview Scheduler<br/>(事件消费 / 日报 / 全景)"]
        MCP["Streamable HTTP MCP"]
        ADM["管理后台 API<br/>(/api/v1/admin/*)"]
    end

    subgraph Storage["存储与记忆引擎"]
        PG[("PostgreSQL")]
        OSS[("Alibaba Cloud OSS<br/>(users/{uid}/...)")]
        HS["Hindsight Sidecar<br/>(user_{uid} / project_{pid} / shared_items)"]
        BL["阿里云百炼 DashScope"]
    end

    CP --> SW --> PX
    VH <--> PX
    VC <--> Server
    PX --> PG & OSS
    MW --> PG & BL & HS
    VW --> PG & BL
    RW --> PG & BL & HS
    MCP --> HS & PG
    ADM --> PG & HS & OSS
    HS --> PG & BL
```

### 2.1 Sidecar 运行约定

- **镜像与服务**：内部 Sidecar 容器（`ghcr.io/vectorize-io/hindsight`），不暴露公网；服务端通过 `HINDSIGHT_BASE_URL` 连接。**未配置或不可达时降级**：听写、整理、协作与项目日报照常运行，全景显示不可用。
- **数据库**：生产复用阿里云 RDS PostgreSQL（`pgvector` + 独立 Schema `hindsight`）；本地 `server/docker-compose.yml` 使用 `pgvector/pgvector:pg17` 与可选 Hindsight profile。
- **计量**：服务端提供内部 OpenAI 兼容网关（`/internal/llm/v1/chat/completions`、`/internal/llm/v1/embeddings`，`HINDSIGHT_INTERNAL_TOKEN` 鉴权），复用管理后台加密存储的百炼 `provider_settings`。Hindsight 与后台任务的 Token 消耗记入 `usage_ledger`（`job_type IN ('memory', 'vocab', 'report')`，`user_id` 可空），不扣成员个人额度。

### 2.2 Memory Bank

| 记忆库 | `bank_id` | 内容与 `tags` | 成员入口的检索权限 |
|---|---|---|---|
| **个人记忆库** | `user_{user_id}` | 本人所有未删除听写（含未归类与各项目的完整原文）与本人创建的事项；`["source:{type}", "project:{pid\|unassigned}"]` | 仅本人 |
| **项目记忆库** | `project_{project_id}` | • 过滤后的听写工作内容：`ep_proj_{episode_id}`，`["project:{pid}", "author:{uid}", "source:{type}"]`<br>• 事项：`item_{item_id}`，`["project:{pid}", "author:{uid}", "source:item"]`<br>• 项目笔记：`note_{note_id}`，`["project:{pid}", "author:{uid}", "source:note"]`<br>• 定稿日报：`daily_report:{YYYY-MM-DD}`，`["project:{pid}", "source:daily_report"]` | 先校验 `ResolveProjectAccess(uid, pid).CanRead()` |
| **项目全景** | `project_{project_id}` / mental model `overview` | 仅 `overview_enabled = true` 时创建与维护 | 同项目 `CanRead()`；项目内 `reflect` 优先命中 |
| **定向分享的事项** | `shared_items` | 不在公开项目里（未归类、私有或邀请制项目）、通过 `item_shares` 单独分享的事项：`["item:{item_id}", "author:{uid}", "source:item"]` | 用 `ListDirectlySharedItemIDs(uid)` 构造 tags，`tags_match: "any_strict"` |

管理后台不受上表限制，可直接读任何库。

- **邀请制项目里的定向分享也进 `shared_items`**：事项有效权限是 max(项目访问, 定向分享)，被单独分享、却不是项目受邀人的成员能读到这条事项，检索也要能找到。公开项目里的不进：全员本来就能读项目库。
- **项目可见性变化**只影响有定向分享的事项是否在 `shared_items`（公开 ↔ 非公开），所以 `SyncProjectItems` 只重同步这些事项，不重写整个项目库。
- **检索的成员筛选**（`member`）：项目库与 `shared_items` 按 `author:{uid}` 过滤；筛选别人时不查个人库（个人库只有本人的内容）。

---

## 3. 数据归属、轻度过滤与移动

### 3.1 分流矩阵

| 数据 | 归属 | 个人记忆库 | 项目记忆库 / 日报 / 全景 | 原文与录音 |
|---|---|---|---|---|
| 听写 | 某项目 | 进入（完整原文） | 过滤后进入 `project_{pid}`；被判为非工作内容的标 `filtered_non_work`，不进 | 仅本人（+ 管理后台） |
| 听写 | 未归类 | 进入 | 不进（`project_memory_status = 'unassigned'`） | 仅本人（+ 管理后台） |
| 语音备注 / 录屏 | 某项目 | 进入 | 生成的事项按事项规则进入 | 事项级 `.wav` 与 `clip.mp4` 跟随项目权限；完整录屏与原始听写仅本人（+ 管理后台） |
| 事项 | 某项目（默认私有） | 本人创建的进入 | 不进；若有定向分享，受邀人经 `shared_items` 检索 | 仅本人 + 定向分享对象 |
| 事项 | 某项目（项目内共享） | 本人创建的进入 | 进入，计入日报与全景（若开启） | 跟随项目权限 |
| 事项 | 未归类 | 本人创建的进入 | 不进；若有定向分享，受邀人经 `shared_items` 检索（私有、邀请制项目里有定向分享的事项同样进 `shared_items`） | 本人 + 定向分享对象 |
| 项目笔记 | 某项目 | — | 进入，计入全景 | 跟随项目权限 |
| 已删除记录 / 密码框输入 | — | 不进（已进入的清理） | 不进（已进入的清理、重算日报、全景标记需要全量重建） | 已销毁 |

### 3.2 单人 Episode 聚合与轻度过滤

`memory.Worker` 的节奏：

1. **Episode 切片**：
   - 个人轨：按 `user_id` 聚合 `deleted_at IS NULL AND personal_memory_status = 'pending'` 的听写（静默 ≥ 10 分钟 / 跨度 ≥ 15 分钟 / 累计 3,000 字封口），写入 `user_{uid}`（`ep_user_{episode_id}`）。
   - 项目轨：按 `(user_id, project_id)` 聚合 `deleted_at IS NULL AND project_id IS NOT NULL AND project_memory_status = 'pending'` 的听写。两条轨各自切片、互不影响：同一成员在别的项目里说的话不会把这个项目的 Episode 切断。个人轨的文档带 `project:{pid|unassigned}` 标签。
2. **轻度隐私与非工作过滤**：每个项目轨 Episode 调一次百炼结构化提取，同时产出**过滤后的工作内容**与**候选专名热词**：
   - 明显私人聊天、生活琐事、情绪吐槽、薪酬人事、密钥密码 → `project_memory_status = 'filtered_non_work'`；
   - 工作内容 → 不过度压缩，保留工单号 `[item_code]`、PR/模块名、现象、回应对象、决策与结论，只去掉口语填充和无关私人细节。写入 `voice_assets.project_summary`，以 `ep_proj_{episode_id}` 写入 `project_{pid}`，标 `included`、记录 `project_doc_id`。
3. **作者能看到过滤结果**：作者自己的听写历史里，`filtered_non_work` 的记录显示「未计入项目日报」。这一期不提供"强制计入"；作者认为判错时，可以把内容写成一条事项。
4. **事项同步**：事项创建、编辑、状态流转、提交 `work_meta`、定向分享变化或移动时，异步以 `item_{item_id}` 同步到个人库、当前项目的 `project_{pid}` 与（按 §2.2）`shared_items`；移出时从旧项目库删除。丢弃（`discarded`）或删除的事项从三处都删掉。
   - 实现：`collab` 的事项变更钩子让 `memory.EnqueueItemSync` 入队，后台 worker 逐条 `SyncItem`（个人库、当前项目库、`shared_items`）；`memory.FlushItemSyncs` 同步跑完队列，供没有 worker 的调用方（集成测试）使用。旧项目库里的 `item_*` 不在请求里删，由下一轮的事件消费者删（§3.3）。

### 3.3 移动、删除的事件记录与定时处理

请求路径只做即时落库并写一条事件到 `project_report_events`，**不直接调用模型、不生成日报**。下一轮定时任务（或 owner / 管理员手动刷新时）统一消费。

1. **请求路径**：
   - **听写删除**：立即销毁 OSS 音频、清空文本、写 `deleted_at` 墓碑（多端立即可见）；若曾进入项目，记 `subject = voice, event = delete`。
   - **听写移动**：按 §1.3 校验后立即改 `voice_assets.project_id`，重置 `project_memory_status`（移入项目为 `pending`，移到未归类为 `unassigned`），并清空 `project_summary` / `project_doc_id`；离开旧项目记 `move_out`，进入新项目记 `move_in`。
   - **事项变更 / 移动 / 删除**：立即写 `items`；离开旧项目记 `move_out` 或 `delete`，新建、修改或进入新项目记 `change` / `move_in`。
   - **笔记删除**：软删除 `memory_notes`，记 `subject = note, event = delete`。
   - `move_out` 与 `delete` 带 `requires_overview_rebuild = true`。
   - 实现（#10）：`projectevents.Recorder` 在改数据的同一个事务里写事件，`affected_date` 是团队时区的日期：听写用它的 `timestamp`；事项移出、删除用它最后一次修改的时间（旧项目的日报在那天显示过它），新建、修改、移入用当前时间。事项被丢弃（`discarded`）记 `change`，同样带 `requires_overview_rebuild = true`。
   - 听写移动接口：`PATCH /api/v1/assets/voice/{take_id}`，请求体 `{"project_id": "<id>" | null}`（`null` 为未归类；缺少 `project_id` 返回 400）。不是说话人的听写返回 404，目标项目没有写权限返回 403。移动同时写 `voice_assets.project_moved_at`：之后客户端迟到的 ASR / 润色 / finalize 请求即使带着原项目，也不会再改它的归属，只有再次移动能改。
   - 项目轨的过滤结果只写回仍在该项目、仍是 `pending` 的听写；过滤进行中被移走或删除的听写保持新状态，已写入的 `ep_proj_*` 按留下的听写重建。
2. **定时任务消费**（按项目、按 `affected_date` 升序合并去重）：
   - 实现（#10）：消费者是 `reports.ProcessPendingEvents`（`server/internal/reports/events.go`），作为一轮的第一步由 `scheduler/events.go` 调用；手动刷新可传项目 ID 只消费该项目。目前它做的是记忆库这一半：
     - 听写 `move_out` / `delete`：按留下的听写重建旧项目库里的 `ep_proj_*`，没有留下的就删掉；被移动听写所在的个人 episode 重新写入，`project:<pid>` 标签跟着听写走。移入的听写由项目轨的过滤写进新项目库（`pending` → `included`），不在消费时写；
     - 事项：只要它已不是该项目里未删除、未丢弃的事项，就从该项目库删掉 `item_*`；仍在项目里的由事项同步保持最新；
     - 笔记 `delete`：从项目库删掉对应文档。
     - 记忆库更新后，项目开着日报时重算受影响日期的日报并级联下游（#12，见下面两条与 §6.1）。
     - 一个项目的记忆库更新或日报重算失败时，它的事件保持 `pending`，下一轮重试（记忆库操作可重复执行）；成功后标 `processed`。每个项目返回受影响的日期（升序）和是否需要全景全量重建，标记全景由全景（#14）接上。
   - 清理或重算 `project_{pid}` 中的对应文档（`ep_proj_*`、`item_*`、`note_*`），并为目标项目写入新文档；
   - `requires_overview_rebuild = true` 时，在 `mental_model_states` 标记 `needs_full_rebuild = true` 并合并 `dirty_dates`，**不立即刷新全景**；
   - 重算受影响日期的项目日报（含已定稿日期：仍有内容就保持 `finalized` 并重新写入 `daily_report:{date}`；没有内容就删除该文档与日报行）；
   - 按 `daily_report_references` 级联重算引用了这些日期的下游日报（§6.1）。
3. **删除项目（软删除，仅 owner）**：`projects.deleted_at` 不触发外键级联，服务端显式处理。成员侧的 `DELETE /api/v1/projects/{id}` 只认 owner（受邀写者、公开项目的写者和管理员都是 403，已删除的项目 404）；管理后台不提供删除项目。
   1. 项目内未删除的听写回到未归类：`project_id = NULL`、`project_memory_status = 'unassigned'`、清空 `project_summary` / `project_doc_id`，并更新 `updated_at`，让客户端的增量同步拿到新归属；个人记录、原文、录音与个人记忆不动。已删除的听写（墓碑）保持原样；
   2. 项目内未删除的事项回到未归类（`version + 1`），保留附件与 `item_shares`；
   3. 软删除项目笔记；删除该项目的 `daily_reports`、`daily_report_references`、`project_report_events`、`mental_model_states`、`project_shares` 与 `vocab_term_sources`（团队热词按来源重算，见 §5）；关闭两个开关；
   以上在同一个事务里完成（先 `SELECT … FOR UPDATE` 锁住项目行，重复删除返回 404）。
   4. 事务提交后：移出的事项逐条走事项同步（§3.2 第 4 条）：个人库里的标签改成 `project:unassigned`，有定向分享的进入 `shared_items`，受邀人仍能检索到；再把项目入队清理：清空 `overview`（`POST …/mental-models/overview/clear`），再 `DELETE /v1/default/banks/project_{pid}`（不存在的库也算成功）。Sidecar 不支持删库时（405、501，或不是"库不存在"的 404），改为 `GET /v1/default/banks/project_{pid}/documents` 分页列出文档并逐个删除。
   5. 清理完成后写 `projects.memory_purged_at`。删除时 Hindsight 连不上，或清理失败，删除请求照常成功，由每一轮定时任务（`scheduler.Tick` 最后一步，`memory.PurgeDeletedProjects`）重试 `deleted_at IS NOT NULL AND memory_purged_at IS NULL` 的项目。从未配置 Hindsight 时不清理，也不写这个时间。
   6. 已知限制：删除时 Hindsight 连不上，事项同步与其他事项改动一样不会重试，`shared_items` 要等事项下次变更才补上（检索在 Hindsight 降级时走 PostgreSQL，不受影响）。
   7. 客户端：两端删除后立即同步项目列表，`projects.py sync-cloud` 清掉已不存在的当前项目，按「未归类」处理并在浮窗提示（§4.2 失效处理）；其他成员在下次同步时同样处理。Web 门户里选中的项目不在列表里时，事项页回到「未归类」，日报页回到全部项目。
4. **删除的撤销窗口**：沿用现有"客户端先隐藏 + 撤销窗口（退出 App 视为放弃撤销）→ 到期发云端幂等 `DELETE` / `batch-delete`"；`retention_days` 本地清理只清本机磁盘。

---

## 4. 客户端「当前项目」（本机保存）

macOS（Swift）与 Windows/Linux（Tauri）各自在**本机配置**里保存规则，不上传服务端。

### 4.1 本机配置

**当前项目沿用两端已有的那一个**：macOS `ProjectStore.current`、Tauri `projects.rs` 的 `Registry.current`。它本来就决定语音备注、截图、录屏落到哪个项目，并且已经跨重启保存。这次让听写也用它，再加上按 App 切换的规则。新增的本机配置保存在 `config.json` 的 `record.dictation` 下：

```json
{
  "record": {
    "dictation": {
      "remember_last_project_per_app": false,
      "default_project": "01J...PROJECT_ID",
      "app_project_bindings": {
        "com.tencent.xinWeChat": "unassigned",
        "com.todesktop.cursor": "01J...PROJECT_ID"
      },
      "app_last_projects": {
        "com.apple.Terminal": "01J...PROJECT_ID"
      }
    }
  }
}
```

- `remember_last_project_per_app` 默认关闭（`false`）；打开后才按 App 记录和恢复上次选择的项目。
- macOS 以 Bundle ID 作 key；Windows / Linux 以小写可执行文件名（去 `.exe`，即 `apps::stem`，如 `wechat`、`cursor`）作 key；`"unassigned"` 表示「未归类」。
- 当前项目为空（`nil`）即「未归类」；只读项目视同「未归类」（沿用 `capture_store` / `captureTarget` 的判断）。
- 升级后配置里残留的旧字段（团队动态开关、App 黑名单等）直接忽略，不读也不删。
- 两端规则由共用测试向量 `tests/current-project-rules/vectors.json` 校验（Rust `project_rules.rs` 与 macOS `CurrentProjectRulesTests` 同读）。

### 4.2 选择规则

**前台切换到某个 App 时**（不包括 Yapper 自身窗口和后台代理），按顺序决定当前项目：

1. 这个 App 有**应用指定项目**（`app_project_bindings[app]`）→ 用它（含指定为「未归类」）；
2. 开了「使用该 App 上次选择的项目」，且 `app_last_projects[app]` 有记录 → 用它；
3. 配置了「默认项目」（`default_project`）→ 用它（也可选「未归类」）；
4. 以上都没有 → **沿用当前项目**。

「默认项目」初始为「沿用当前项目」。选回这一项会清除默认项目。与按 App 指定项目一样，设置在下次切换 App 时生效；自动切换不会写入该 App 的上次选择。

启动时仅记录当前前台 App，不触发规则，以保留上次退出前的当前项目。

**用户手动切换项目时**（浮窗、灵动岛、菜单栏、主窗口、设置）：

- 只改变当前项目，不改这个 App 的应用指定项目；
- 开了「使用该 App 上次选择的项目」时，同时写入 `app_last_projects[当前 App]`。

**失效处理**：规则命中的项目已删除或当前用户已无写权限时（或云同步移除/降权当前项目后），按「未归类」处理，并在浮窗上显示提示。

**适用范围**：听写、语音备注、录屏、截图都用同一个当前项目，以**开始录制那一刻**的前台 App 为准。

> 代价：没有应用指定项目、可用的上次选择规则或默认项目时，App 会沿用上一个 App 的项目。要防止，就把它指定为「未归类」；浮窗上始终显示当前项目。

### 4.3 界面入口

- **浮窗 / 灵动岛**：显示当前项目（或「未归类」），点击展开列表切换（只列出有写权限的项目 +「未归类」）；只要「录屏与事项」或「听写」任一开启即显示；
- **菜单栏 / 系统托盘**：查看和切换当前项目（同上，只列有写权限的项目 +「未归类」）；
- **设置 → 听写**：「默认项目」菜单（沿用当前项目、未归类或任意可写项目）；「使用该 App 上次选择的项目」开关；「按应用指定项目」列表（从近期或已安装的应用添加，可选任意可写项目或「未归类」）；
- **听写历史**：每条显示所属项目（或「未归类」），支持「移动到项目…」；`filtered_non_work` 显示「未计入项目日报」；
- **请求**：ASR / 润色代理请求带 `X-Blurt-Project-Id`（未归类不传；`X-Yapper-Project-Id` 同义）；`POST /api/v1/assets/voice/finalize` 带 `project_id`。语音备注同样带上（取开始录音时的项目）。服务端校验写权限，无权或项目不存在时按「未归类」保存，不阻塞上屏：代理请求的归档与校验都在后台队列里做。
- **同一条听写的多个请求**（ASR 分片、润色、finalize 到达顺序不定）：带了可写项目的请求把它放进该项目，但只在项目轨还没开始处理之前（`project_memory_status` 为 `unassigned` / `pending`）；没带项目的请求（如之后只改文字的 finalize）不会把它移出项目。被说话人移动过的听写（`project_moved_at` 不为空）不再被这些请求改动，见 §3.3。

---

## 5. 双层自动热词

团队版以 PostgreSQL 中的词库为准。Mac、Windows/Linux 和 Web 都读取当前成员的词库，编辑时只提交变动的词。桌面端首次升级时把旧文件中的个人词、纠错建议和隐藏记录导入，同一文件仅归入首次导入的账号。之后保存导入标记。Mac 升级后会清理旧文件中的预置词，保留用户教过的读音、个人词和隐藏记录。日常词库编辑写入服务端。

团队服务端的预置词为零。Mac 和 Windows 团队版共用同一份服务端词库。每次团队 ASR 请求都由代理在调用模型前，用一条只读查询选取最多 64 个启用的词。词键忽略大小写、空白、连字符和下划线，送进模型的词保留配置的拼写。个人手动或学到的写法优先于团队词，隐藏或拒绝对本人所有设备生效。选词时优先考虑当前上下文提到的词和读音。云端润色按同一规则从输入里匹配最多 40 个词。它们都是模型提示，输出大小写由模型决定。

- **个人热词**（`scope = 'user'`）：从本人全部有效听写与事项中总结，与项目、可见性无关。
- **团队热词**（`scope = 'team'`）：**只从公开项目**的 `included` 听写与事项中总结。每个词记录来源项目（`vocab_term_sources`）；每晚只用当前仍公开的项目重算，某个词的来源都不再公开时，从团队词表移除。

实现（#17）：

- **候选词从哪来**：
  - 归到项目的听写：项目轨的过滤调用（§3.2 第 2 条）同时给出候选词。所有候选词都进说话人的个人热词；只有**出现在被保留（`included`）的片段原文里**的词，才带上这个项目作为团队候选。被判为非工作内容的片段里的词只进个人热词。
  - 未归类的听写：个人轨的 Episode 写入个人库之后，对其中未归类的听写单独做一次只提取热词的调用（`job_type = 'vocab'`），结果只进个人热词。每个 Episode 只做一次；未配置 Hindsight 时个人轨整体不处理，这一步也不做。
  - 用户纠错（`vocab` 自己每 15 分钟一轮，看最近 7 天）：纠正后的词都进个人热词；听写是公开项目里的 `included` 时，同时作为该项目的团队候选。
  - 公开项目的名称：每轮直接进团队热词，来源记为该项目。
- **升级为团队热词**：团队候选先在 `vocab_term_sources` 记一笔（词, 来源项目），再沿用原规则：至少 2 名成员的个人热词里都有这个词（或它已在团队词表里）才进团队词表。
- **每晚重算**：`scheduler.Tick` 的一步，团队时区到了定稿时刻（`DAILY_REPORT_FINALIZE_HOUR`）后每天一次（进程内记录）。删除来源里没有任何"仍公开且未删除"项目的团队词；管理员手动添加的词（`source = 'manual'`）不受影响。来源记录本身不删，项目重新公开后，新的候选会让词再升级回来。管理员改名时来源跟着新词走。
- **墓碑优先级不变**：成员删除或拒绝的词仍记在 `user_vocab_overrides`，同步时照样挡住团队词；重算不动它们。
- 成员在 Web 侧栏「个人词库」管理自己的词条，在同页的「我隐藏的团队词」可以恢复自己的团队词。列表按词键匹配，包括因拒绝同名纠错建议而隐藏的团队词。恢复时服务器递增该账号对该词的恢复版本；客户端收到新版本后，采用团队拼写、读音和来源，保留已启用的个人词。旧设备重传的删除记录不会覆盖这次恢复；收到新版本的设备仍可再次隐藏该词。
- **事项暂未接入**：事项同步没有模型调用，目前还没有从事项里提取候选词的步骤（#17 之前也没有），个人与团队热词实际只来自听写和公开项目名称。接入时按同样的规则：所有候选进个人热词，公开项目里的事项才带项目作为团队候选。

---

## 6. 项目日报、项目全景与 MCP

### 6.1 项目日报（`daily_reports`）

只针对 `daily_report_enabled = true` 的项目（公开、邀请制、私有都可以开）。

1. **数据源**（指定项目 + 指定日期 `00:00–24:00`，`TEAM_TIMEZONE=Asia/Shanghai`）：
   - 该项目当天 `project_memory_status = 'included'` 的听写（`project_summary`、时间、说话人、`app_name`）；
   - 该项目当天有变更的事项（未删除、非 `discarded`；`[item_code]`、负责人、状态、PR/Commit/修复说明）；
   - 两路合并成一条按时间升序的时间线交给模型整理。
2. **克制归并**：
   - 默认每条值得记录的进展独立出现（`kind = "standalone"`）；
   - 只有记录里有具体依据（同一 `[item_code]` / 工单 / PR、明确回应前面的反馈、同一事项当天连续推进）时，才合并成一条脉络（`kind = "linked_thread"`），并写明依据（`evidence_reason`）；
   - 只写记录明确支持的进展，不推断没出现的起因、结论或计划；
   - 当天全是零散动态时，一份简短的动态列表就是完整日报。
   - **长日报**：2026-12-14 排查发现，12 月 7 日的日报在 2,000 个输出 token 处截断，反复重算同一天使 701 条变更积压。每次刷新全景前都要处理这些变更，所以全景也停在 12 月 7 日。现在先给 4,096 个输出 token，超过 24 条记录直接给 8,192。只有 JSON 解析失败且用满额度时才加到 8,192 重试。仍被截断就按时间对半拆分，分批校验来源与历史引用，按原顺序合并摘要和条目。单条仍失败或其他模型错误走原有降级流程，保留已有的正常日报，不写入半份结果。
3. **引用以前的日报**：
   - 生成日期 `D` 的日报时，从 PostgreSQL 取该项目 `report_date < D` 的相关日报（近期日报、命中同一 `[item_code]` 的日报）作为可引用候选；Hindsight 可用且有明确延续线索时，再对 `project_{pid}` 做一次受限 `recall`（`OccurredEnd = 当天 00:00`）；
   - 历史背景写进条目的 `history_context`，与 `today_progress` 分开；
   - 模型输出实际引用的日期 `referenced_report_dates`，服务端校验（`< D`、该项目真实存在的日报）后写入 `daily_reports.referenced_dates` 与 `daily_report_references`（`CHECK (referenced_report_date < report_date)` 保证无环）；
   - 某天 `D1` 的日报变化或被清空时，反查引用 `D1` 的下游日期，按日期升序重算；下游内容也变化时继续向后传播，直到不再变化。
   - 实现（#12，`server/internal/reports/cite.go`）：
     - 候选：该项目 `D` 之前最近 5 份日报，加上 60 天内正文里出现当天记录同一工单号（`PROJ-12` 这类）的最多 3 份；当天记录有工单号且 Hindsight 可用时，再对 `project_{pid}` 做一次 `recall`（标签 `source:daily_report`，时间窗截止当天 00:00），从结果的 `report_date` 元数据补最多 2 份。recall 失败只记日志，不影响生成。候选以 `[report:YYYY-MM-DD] 摘要` 加缩进的条目（含它自己的历史背景）写进提示词。
     - 引用写在条目上：`history_context` 与 `referenced_report_dates`；`text` 只写当天进展。服务端只认**提供过的候选**里早于 `D` 的日期（候选本身就是该项目真实存在的日报），一个有效日期都没有的条目丢掉历史背景。日报的 `referenced_dates` 是各条目引用日期的并集（升序），与 `daily_report_references` 在同一事务里替换。
     - "内容变了"按 `content_md` 比较（新建、删除也算）；只改状态（`updating` → `finalized`）不算。`content_md` 里有「历史背景」一节与引用日期，所以上游内容变了，引用它的日报重算后一般也会变。
     - 删除日报时删掉它自己的引用行；**引用它的下游行保留**，这样下游能被反查到，重算时该日期已不是候选，引用随之消失。
     - 级联在 `regenerateAndCascade` 里：每次取最小的待算日期，强制重算（不看 `source_watermark`，会调模型），定稿日期保持 `finalized` 并重写 `daily_report:{date}`，到了定稿时刻的未定稿日期按定稿写；内容变了才把引用它的日期加入待算。引用只指向更早的日期，所以一定会结束。晚于今天的日期忽略。
     - 不只事件会触发级联：一轮里今日更新、02:00 定稿、owner 手动刷新，只要某天的内容变了，同样沿引用往后算（例如 02:00 定稿昨天时补进了深夜的新记录，今天已引用昨天的日报会跟着重算）。
4. **调度**：
   - 服务启动 1 分钟后检查一次，若有等待超过 30 分钟的项目变更，提前跑一轮正常调度，沿用同样的记忆更新、日报定稿和全景刷新条件。正常的半小时节奏保持不变。
   - **每 30 分钟**一轮：先消费 `project_report_events`；再只为**上次生成后有新听写、新事项或刚处理过事件**的已开启项目更新今日日报（`status = 'updating'`）；
   - **次日 02:00**（团队时区，`DAILY_REPORT_FINALIZE_HOUR` 可调）：先消费事件，再定稿昨日日报（`finalized`）并写入 `daily_report:{date}`；**当天没有任何内容的项目不生成日报**；
   - 查询（`GET /api/v1/reports/daily`、MCP）只读数据库已有的日报，不触发生成。
   - **一轮的入口**：所有定时任务按"一轮"执行，入口是 `scheduler.Scheduler.Tick(ctx, now)`（`server/internal/scheduler`），`now` 由调用方给出。生产环境每 30 分钟用真实时间调一次（`MEMORY_WORKER_ENABLED` 打开时）；测试直接传要模拟的时间（白天某一轮、次日 02:00、满 7 天），不真实等待。定稿是否到点按 `now` 在团队时区的小时判断；"已定稿"直接读日报行的 `status`，所以重启后也不会重复定稿（同一日期已 `finalized` 且内容时间没变就跳过；仍是 `updating` 但内容没变的，直接改成 `finalized` 并写入项目记忆库，不再调模型）。事件消费、全景每日刷新和每晚团队热词重算都加进这一轮，顺序按上面的规则；个人热词的纠错挖掘与时间点无关，仍是 `vocab` 自己每 15 分钟一次。
   - **"有没有变化"怎么判断**：`source_watermark` 是生成时该项目当天所有听写（含还在过滤、被过滤掉、已删除的）与事项的最晚变更时间；本轮算出的值与日报行里的相同就跳过，不调模型。当天没有可写的记录时删除已有的日报行与 `daily_report:{date}` 文档。
5. **手动刷新**：
   - 成员入口：只有项目 owner 能刷新（立即消费该项目事件、重算目标日期并级联下游；事件已经重算过目标日期时不再重复调模型）；
   - 管理后台：管理员可刷新任何已开启的项目；
   - 其他有读权限的成员只能查看。
6. **输出**：单项目日报返回主视图（`summary`、`highlights`、`content_md`）与明细（`sections`、成员活跃统计）。接口与 MCP 返回同一结构：`{start_date, end_date, timezone, projects: [{project_id, project_name, permission, days: [...]}]}`，`days` 按日期倒序；每天是 `{report_date, status, summary, highlights[{kind, text, evidence_reason, source_refs, author_ids, author_names, time, history_context, referenced_report_dates}], content_md, sections{records, members}, referenced_dates, source_watermark, generated_at}`（`history_context`、`referenced_report_dates` 只在条目引用了以前的日报时出现）。按成员筛选时只留该成员的记录和其参与的条目，没有记录的日期不返回。指定的项目没开日报返回 `409 daily_report_off`。
7. **开关在哪里**：项目 owner 在 Web 项目设置、Windows/Linux 与 Mac 的项目「共享」面板里打开或关闭「项目日报」（`PATCH /api/v1/projects/{id}` 的 `daily_report_enabled`）；本地项目列表随项目同步带上这个开关。指定 `project_id` 时校验 `CanRead()` 与开关，可查单日或多日（≤ 31 天）；不指定时返回调用者有权访问且已开启日报的所有项目，按项目分组。

### 6.2 项目全景（`project_{pid}` / `overview`）

只针对 `overview_enabled = true` 的项目。

1. **定义**：`mental_model_id = "overview"`，`tags = ["project:{pid}"]`，`max_tokens = 2048`，`trigger = {mode: "delta", refresh_after_consolidation: false, exclude_mental_models: true}`。`source_query` 面向项目负责人与核心成员的**高空全局视角**，只提炼三个可选板块：**项目大方向概述**（当前阶段与 2–4 条一级业务/产品/技术主线）、**风险预警**（1–3 条系统性/结构性风险）、**规划建议**（1–3 条紧扣项目事实的优先级收口或验证建议）。日常动态、具体 UI/参数细节、工单流水留在日报，不进全景；**宁缺毋滥**——某板块缺少大层面依据时直接省略，项目记录仅为一两天的零散测试/提问/割裂片段、不足以提炼主线且无架构类项目笔记时输出留白标记 `[[NO_OVERVIEW]]`（读接口与 MCP 统一归一化为空字符串 `""`，绝不为了凑内容陈列流水）。
   - **为什么这样定（2026-12-14 实测）**：早期 `source_query` 要求按「持续推进事项 + 已确认决策 + 未解除风险」逐条保留工单/模块/成员并禁止推断规划，在真实数据上会退化成 3,000–4,400 字的历史流水账，连仅有 1 晚零散提问与麦克风测试的项目也会硬凑出十余条条目和元口径说明。改用「准入判断前置 + 三板块可选 + 400–750 字精炼上限 + `exclude_mental_models: true`」并在真实数据与合成场景（多天活跃项目、单晚零散项目、无主线杂项项目、单篇架构笔记项目及噪声日 `delta` 增量刷新）上验证 4 轮后：活跃项目收敛到 ~900 字全局概览且面对次日 5 条琐碎 UI/运维噪声时 `delta` 保持 `content_unchanged`；两个零散/杂项项目在连续多轮测试中均稳定返回 `[[NO_OVERVIEW]]`；单篇架构笔记项目正常产出概览不误杀。
2. **每日刷新**（02:00 定稿之后，同项目开了日报则排在其定稿之后）：
   1. 先消费该项目全部待处理事件，确认受影响的记忆文档、日报与下游日报都已更新；
   2. 若项目四类有效内容（未删除且 `included` 的听写、未删除且非 `discarded` 的项目内共享事项、非空日报、未删除的项目笔记）**全空**：未变化时跳过，否则调用 `POST /v1/default/banks/project_{pid}/mental-models/overview/clear`；
   3. 有有效内容时，先读取 `GET /v1/default/banks/project_{pid}/mental-models/overview` 核对定义：404 自动补建；若名称、`source_query`、`tags`、`max_tokens` 或 `trigger` 与当前服务端定义不一致（如升级提示词或项目改名），先调用 `PATCH /v1/default/banks/project_{pid}/mental-models/overview` 同步定义并记为需全量重建；
   4. **上次刷新后没有任何变化且定义未漂移**（无新听写、事项、笔记、定稿日报，也无移出或删除）→ **整个跳过**，满 7 天也不重建；
   5. 否则满足任一条件就做全量重建（`{"mode": "full"}`）：`needs_full_rebuild = true`（有移出或删除）；模型定义刚新建或同步；当前存储内容为空或为 `[[NO_OVERVIEW]]`（避免对留白标记跑增量 patch）；距 `last_full_rebuild_at` 满 7 天（或从未全量重建）。都不满足则增量（请求体省略 `mode`、发送 `{}`，由 Hindsight 1.3.1 按模型的 `trigger.mode = "delta"` 执行；显式传 `{"mode": "delta"}` 会被返回 `422`）；
   6. 全量重建或清空成功后，清零 `needs_full_rebuild`、`dirty_dates`，重置 `last_full_rebuild_at = now()`。
3. **手动刷新**：与日报相同（成员入口仅 owner；管理后台的管理员可刷新任何项目），同样先消费事件；手动刷新不受"没有变化就跳过"限制。
4. **没有 Hindsight 时**：全景完全依托 Hindsight，不另建 PostgreSQL 版本。接口返回 `degraded: true`、`degraded_reason`（`"disabled"` 或 `"unreachable"`）与 `notice`，Web 显示不可用，日报不受影响。
5. **实现（#14，`server/internal/reports/overview.go`）**：
   - 开关在 Web 项目设置、Windows/Linux 与 Mac 的项目「共享」面板里由 owner 切换（`PATCH /api/v1/projects/{id}` 的 `overview_enabled`，也可在创建项目时传入）。开启时创建 `mental_model_states` 行并向 `POST /v1/default/banks/project_{pid}/mental-models` 发送 `{"id": "overview", "tags": ["project:{pid}"], "max_tokens": 2048, "trigger": {"mode": "delta", "refresh_after_consolidation": false, "exclude_mental_models": true}}`（409 幂等；若当时连不上 Hindsight 则记录 `last_error`，开关仍保存，下次刷新若遇 404 自动补建，若定义漂移通过 `PATCH` 同步）。
   - `ProcessPendingEvents` 在标记事件 `processed` 的同一事务里把带 `requires_overview_rebuild = true` 的日期并入 `mental_model_states.dirty_dates` 并置 `needs_full_rebuild = true`。
   - 每日刷新作为 `scheduler.Tick(ctx, now)` 里定稿之后的一步（每天一次，重启后按 `last_refreshed_at >= 当日定稿时刻` 跳过已刷新的项目；失败时不推进当日完成标记，下一轮重试）。`source_watermark` 取该项目有效 `included` 听写、未丢弃事项、已定稿日报与有效项目笔记的最大 `updated_at`。
   - `GET /api/v1/reports/overview` 与 MCP `get_project_overview` 只读，返回 `{project_id?, degraded?, degraded_reason?, notice?, projects: [{project_id, project_name, permission, content, last_refreshed_at?, last_full_rebuild_at?, last_refresh_mode?, needs_full_rebuild?, dirty_dates?, degraded?, degraded_reason?, notice?}]}`；`content` 会过滤 `[[NO_OVERVIEW]]` 留白标记返回空字符串；指定未开启全景的项目返回 `409 overview_off`。
   - 定稿日报写入项目记忆库失败时（#11 遗留问题），`hindsight_doc` 保持为空，后续轮次看到定稿行且 `hindsight_doc = ''` 会直接重试写入 `project_{pid}`，不再重复调模型。

### 6.3 项目笔记（`memory_notes`）

- 只能由 Agent 通过 MCP `save_memory_note(scope="project")` 写入（需项目写权限，不认 `role = 'admin'`），在事务里落库 `memory_notes`（`hindsight_doc_id = "note_" + id`），Hindsight 启用时同步写入 `project_{pid}`（写入失败则回滚，不留孤立行）；未配置 Hindsight 时仍落库 `memory_notes` 并返回 `ok: true, degraded: true`。`scope="mine"` 只写个人库 `user_{uid}`，不进 `memory_notes`。
- Web 项目页有只读的笔记列表（`GET /api/v1/projects/{id}/notes`，按 `CanRead()` 过滤，无管理员旁路）；**笔记作者（即使之后失去项目权限）或项目 owner** 可以删除（`DELETE /api/v1/projects/{id}/notes/{note_id}`，同事务软删除并记 `subject = note, event = delete` 事件，下一轮从项目库移除，见 §3.3）。这一期不提供网页新建或编辑。

### 6.4 MCP 工具（`server/internal/mcp/server.go`）

`/mcp` 端点，个人长效令牌（`Authorization: Bearer blt_mcp_...`）。**所有工具按调用者的成员权限执行，管理员没有例外。**

1. **`list_projects`**：调用者可访问的项目，含 `visibility`、`permission`、`daily_report_enabled`、`overview_enabled`。
2. **`recall_memory`**：`scope` 为 `mine` | `project` | `all`（默认）。`project` 传 `project_id` 时校验 `CanRead()` 后查该库；不传时并行检索所有可访问项目库 + 定向分享事项。支持 `mode="facts" | "reflect"`、`member`、`start_date` / `end_date`、`limit`。未配置 Hindsight 时退回 PostgreSQL 文本检索（返回 `degraded: true`），范围相同：`mine` = 本人听写与事项，`project` = 可读项目里的事项与项目笔记 + 分享给本人的事项。
3. **`get_project_daily_report`**：`project_id`（可选）、`date`、`start_date` / `end_date`（≤ 31 天）、`member`；不传 `project_id` 时返回所有可访问且已开启日报的项目。
4. **`get_project_overview`**：`project_id`（可选）；不传时返回所有可访问且已开启全景的项目。
5. **`save_memory_note`**：`scope="mine"` 写 `user_{uid}`；`scope="project"` 校验写权限后写项目笔记。

旧的 `get_team_daily_report`、`recall_memory(scope="team")` 删除，不保留别名。

---

## 7. HTTP API 与 Web

### 7.1 成员接口

1. **项目**（`server/internal/collab`）：`POST /api/v1/projects`、`PATCH /api/v1/projects/{id}` 设置 `visibility`（`public | invite_only | private`）、`daily_report_enabled`、`overview_enabled`（仅 owner）。扩大可见范围时，`PATCH` 先返回 `409 confirm_required` 与受影响条数，客户端确认后带 `confirm: true` 重发。邀请接口只改 `project_shares`，不再改 `visibility`。
2. **听写**（`server/internal/assets`）：
   - `POST /api/v1/assets/voice/finalize`：可带 `project_id`（无写权限则按未归类保存）；
   - `PATCH /api/v1/assets/voice/{take_id}`：`project_id` 为字符串或 `null`（未归类），仅说话人本人可调用；
   - `GET /api/v1/assets/voice`：返回 `project_id`、`project_name`（项目已删除或未归类时为空字符串）、`project_memory_status`、`project_summary`；录音下载只限本人。可按 `source_type`（不传为全部类型）、`project_id`（`unassigned` 为未归类）、`q`（文字或 App 名，`%` `_` 按字面匹配）、`from` / `to`（听写时间，RFC 3339；只写日期的 `to` 含当天）筛选，返回 `server_time`；
   - `POST /api/v1/assets/voice/batch-move`：`{"project_id": "<id>" | null, "take_ids": [...]}` 或 `{"project_id": ..., "filter": {...}}`（`filter` 的字段同上面的筛选，另须带 `listed_at`，即列表返回的 `server_time`；服务端只处理 `created_at` 不晚于它的听写，所以列表加载之后才到服务端的听写，哪怕时间更早，也不会被一起处理。`filter` 里有未知字段、非字符串值（含 `null`）、无法解析的日期或缺少 `listed_at` 时返回 `400 bad_filter`，`take_ids` 与 `filter` 同时出现也返回 400）。目标项目先校验一次写权限（403 时一条都不动），然后逐条走单条移动的逻辑，所以每条听写的 `move_out` / `move_in` 事件、`project_moved_at` 都和单条移动一样；不属于调用者的 `take_id` 跳过。返回 `moved_count`（本来就在目标项目里的不计入）；有听写没能移动时返回 500 和 `failed_take_ids`，再移一次没有副作用；
   - `POST /api/v1/assets/voice/batch-delete`：同样接受 `take_ids` 或 `filter`，每次最多同时删 4 条；某条失败时继续删其余的，最后返回 500 和 `failed_take_ids`（客户端照旧整批重试，删除是幂等的）；
   - 用 `filter` 选择时最多 500 条（`assets.MaxFilteredBatch`），超出返回 `422 too_many` 和 `limit`，一条都不改。按 `take_ids` 选择不设上限，桌面端的批量删除不受影响。为什么批量不需要新的处理流程：事件消费者本来就按「项目 + 日期」合并，每个日期的日报只重算一次，全景每个项目只标记一次重建，每轮最多重算 20 个日期（§3.3、§6.1）；500 条的上限让一次请求和它带来的重算都控制在几轮定时任务之内。
3. **事项**：`PATCH /api/v1/items/{id}` 改 `project_id` 时，要求调用者是事项 owner 或原项目 owner，并对目标项目有写权限。
4. **日报与全景**（`server/internal/reports`）：
   - `GET /api/v1/reports/daily`、`GET /api/v1/reports/overview`：只读，按 `CanRead()` 过滤；
   - `POST /api/v1/reports/daily/refresh`、`POST /api/v1/reports/overview/refresh`：传 `project_id` 时要求调用者是该项目 owner，否则 `403`；不传时刷新调用者作为 owner 且已开启对应开关的项目，没有这样的项目返回 `403`。
5. **项目笔记**：`GET /api/v1/projects/{id}/notes`（`CanRead()`）、`DELETE /api/v1/projects/{id}/notes/{note_id}`（作者或项目 owner）。

### 7.2 管理后台接口（`/api/v1/admin/*`，`role = 'admin'`）

- `GET /api/v1/admin/assets/voice`：所有成员的听写（含原文），按成员、项目（`project_id`，含 `project_id=unassigned` 筛未归类）、来源、状态筛选与服务端分页；
- `GET /api/v1/admin/assets/voice/{take_id}/audio-url`：为任意成员未删除的听写生成短期 OSS 录音下载链接（成员侧 `/api/v1/assets/voice/{take_id}/audio-url` 仍只限本人）；
- `GET /api/v1/admin/usage/ledger`：用量流水；
- `GET /api/v1/admin/projects`、`GET /api/v1/admin/reports/daily`、`GET /api/v1/admin/reports/overview`、`GET /api/v1/admin/projects/{id}/notes`（只读，`can_delete: false`）：所有项目的数据，不受可见性限制；
- `POST /api/v1/admin/reports/daily/refresh`、`POST /api/v1/admin/reports/overview/refresh`：刷新任何已开启的项目（不传 `project_id` 时刷新全部已开启项目；若无已开启项目返回空列表 `200`）。

### 7.3 Web 界面（`web/apps/admin`）

1. **项目设置**：选择可见性（公开 / 邀请制 / 私有）、两个开关；只有邀请制显示成员管理；扩大可见范围时弹出确认。
2. **项目日报与全景页（成员页面）**：项目选择器（默认「全部已开启项目」）；只有当前用户是该项目 owner 时显示「刷新日报」「刷新全景」；全景卡片显示内容、更新时间与刷新方式；日报主视图区分「历史背景」与「今日进展」并标出引用的日期，底部折叠「详细记录」，支持日期范围、成员筛选与 Markdown 原文。
3. **项目笔记**：项目页只读列表，作者或 owner 显示删除。
4. **听写历史（成员页面，侧栏「听写历史」）**：只列本人的听写，默认只看听写，可切换语音备注、录屏或全部类型；按项目（含「未归类」）、关键字、日期范围筛选，服务端分页。可以逐条勾选、按住 Shift 连选、勾选整页（翻页后已选的保留），整页勾满且还有更多时可以「选择全部 N 条」（超过 500 条时提示缩小筛选范围）。选中后可以「移到项目…」（「未归类」和有写权限的项目）或「删除」。删除先确认，无法撤销；移进其他成员能看到日报或全景的项目（非私有且开了日报或全景）时先确认，确认框写明会计入日报、全景还是两者，并说明本人和团队管理员仍可查看原文和录音。确认框、提示和空列表按当前类型称呼（听写、语音备注、录屏，全部类型时称「记录」）。点「选择全部」时记下当时的筛选条件、条数和列表的 `server_time`，之后翻页、刷新都不改变它；操作时发送这份筛选和 `listed_at`。改筛选会清空选择；新筛选的结果到达之前不能勾选。
5. **管理后台页面**（侧栏「管理后台」分区）：「全部项目」页展示所有项目（含私有与邀请制）的列表、项目笔记（只读）、项目全景与项目日报，支持单个项目与全部已开启项目手动刷新；「用量与听写」保留双表分页与筛选，新增按项目筛选（含「未归类」）、项目名列与录音下载按钮。

---

## 8. 数据库结构

线上尚未投产，本次**不写增量迁移**：直接改写 `0001_init.sql` 与 `0003_hindsight_memory.sql` 为最终结构，部署时清空数据库与 Hindsight 重建（步骤见 [docs/release/team-cloud-reset.md](../release/team-cloud-reset.md)）。与当前结构相比的变化：

```sql
-- 0001: projects —— 三种可见性 + 两个开关
CREATE TABLE IF NOT EXISTS projects (
    id                   TEXT PRIMARY KEY,
    owner_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key                  TEXT NOT NULL,
    name                 TEXT NOT NULL,
    description          TEXT NOT NULL DEFAULT '',
    visibility           TEXT NOT NULL DEFAULT 'private'
                         CHECK (visibility IN ('public', 'invite_only', 'private')),
    daily_report_enabled BOOLEAN NOT NULL DEFAULT false,
    overview_enabled     BOOLEAN NOT NULL DEFAULT false,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at           TIMESTAMPTZ,
    memory_purged_at     TIMESTAMPTZ  -- 删除后项目记忆库已清理（§3.3 删除项目）
);

-- 0003: 删除 user_memory_prefs 表

-- 0003: voice_assets —— 项目归属与 project_* 状态（取代 team_*）
ALTER TABLE voice_assets
    ADD COLUMN IF NOT EXISTS app_name               TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS app_bundle             TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_id             TEXT REFERENCES projects(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS personal_memory_status TEXT NOT NULL DEFAULT 'pending'
        CHECK (personal_memory_status IN ('pending', 'processing', 'indexed', 'skipped', 'deleted', 'failed')),
    ADD COLUMN IF NOT EXISTS personal_doc_id        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_memory_status  TEXT NOT NULL DEFAULT 'unassigned'
        CHECK (project_memory_status IN ('unassigned', 'pending', 'processing', 'included', 'filtered_non_work', 'failed')),
    ADD COLUMN IF NOT EXISTS project_summary        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_doc_id         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS deleted_at             TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_voice_assets_project_pending
    ON voice_assets (user_id, project_id, timestamp ASC)
    WHERE deleted_at IS NULL AND project_id IS NOT NULL AND project_memory_status = 'pending';
CREATE INDEX IF NOT EXISTS idx_voice_assets_project_ts
    ON voice_assets (project_id, timestamp ASC)
    WHERE deleted_at IS NULL AND project_id IS NOT NULL;

-- 0003: 团队热词来源项目
CREATE TABLE IF NOT EXISTS vocab_term_sources (
    term_key   TEXT NOT NULL,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hits       INT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (term_key, project_id)
);

-- 0003: daily_reports —— 只剩项目日报
CREATE TABLE IF NOT EXISTS daily_reports (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    report_date      DATE NOT NULL,
    status           TEXT NOT NULL DEFAULT 'updating' CHECK (status IN ('updating', 'finalized')),
    summary_text     TEXT NOT NULL DEFAULT '',
    highlights_json  JSONB NOT NULL DEFAULT '[]'::jsonb,
    content_md       TEXT NOT NULL DEFAULT '',
    sections_json    JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_refs      JSONB NOT NULL DEFAULT '[]'::jsonb,
    referenced_dates JSONB NOT NULL DEFAULT '[]'::jsonb,
    hindsight_doc    TEXT NOT NULL DEFAULT '',
    source_watermark TIMESTAMPTZ,            -- 生成时看到的最新内容时间，用于"没有变化就跳过"
    generated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, report_date)
);

CREATE TABLE IF NOT EXISTS daily_report_references (
    project_id             TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    report_date            DATE NOT NULL,
    referenced_report_date DATE NOT NULL,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, report_date, referenced_report_date),
    CHECK (referenced_report_date < report_date)
);
CREATE INDEX IF NOT EXISTS idx_daily_report_refs_target
    ON daily_report_references (project_id, referenced_report_date);

-- 0003: 移动 / 删除 / 变更事件
CREATE TABLE IF NOT EXISTS project_report_events (
    id                        TEXT PRIMARY KEY,
    project_id                TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    affected_date             DATE NOT NULL,
    subject_type              TEXT NOT NULL CHECK (subject_type IN ('voice', 'item', 'note')),
    subject_id                TEXT NOT NULL,
    event_type                TEXT NOT NULL CHECK (event_type IN ('move_in', 'move_out', 'change', 'delete')),
    doc_id                    TEXT NOT NULL DEFAULT '',
    requires_overview_rebuild BOOLEAN NOT NULL DEFAULT false,
    status                    TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processed')),
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at              TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_project_report_events_pending
    ON project_report_events (project_id, affected_date ASC)
    WHERE status = 'pending';

-- 0003: 项目笔记
CREATE TABLE IF NOT EXISTS memory_notes (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    author_id        UUID REFERENCES users(id) ON DELETE SET NULL,
    title            TEXT NOT NULL DEFAULT '',
    content          TEXT NOT NULL,
    hindsight_doc_id TEXT NOT NULL UNIQUE,
    deleted_at       TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_memory_notes_project_active
    ON memory_notes (project_id, updated_at DESC)
    WHERE deleted_at IS NULL;

-- 0003: 全景状态
CREATE TABLE IF NOT EXISTS mental_model_states (
    project_id           TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    model_id             TEXT NOT NULL DEFAULT 'overview',
    last_refreshed_at    TIMESTAMPTZ,
    last_full_rebuild_at TIMESTAMPTZ,
    last_refresh_mode    TEXT NOT NULL DEFAULT '' CHECK (last_refresh_mode IN ('', 'delta', 'full', 'clear')),
    source_watermark     TIMESTAMPTZ,        -- 上次刷新时看到的最新内容时间
    needs_full_rebuild   BOOLEAN NOT NULL DEFAULT false,
    dirty_dates          JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_error           TEXT NOT NULL DEFAULT '',
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

`items`、`item_shares`、`project_shares`、`vocab_terms`、`user_vocab_overrides`、`usage_ledger` 保持现状（`project_shares` 的语义改为"只在邀请制下生效"）。

---

## 9. 拟定文案（待 copy-judge 审）

> [!IMPORTANT]
> 合入前所有新增/修改文案须运行 `python3 tools/copy-check.py` 并经独立 copy-judge 评审，再列新旧对照给 founder 确认。

| 位置 | 中文 | English |
|---|---|---|
| 项目可见性 | 公开 · 仅受邀成员 · 仅自己 | Public · Invited Only · Only Me |
| 扩大可见范围的确认 | 已有 %d 条内容将对更多人可见。 | %d existing entries will be visible to more people. |
| 项目功能开关 | 项目日报 · 项目全景 | Daily Report · Project Overview |
| 不属于任何项目 | 未归类 | Unassigned |
| 设置：默认项目 | 默认项目 · 沿用当前项目 | Default Project · Keep Current Project |
| 设置：记住上次项目 | 使用该 App 上次选择的项目 | Use last project for each app |
| 设置：按应用指定 | 按应用指定项目 · 添加应用… · 移除 | Default Project by App · Add App… · Remove |
| 浮窗 / 历史：切换与移动 | 切换项目 · 移动到项目… | Switch Project · Move to Project… |
| 听写历史：被过滤 | 未计入项目日报 | Not in daily report |
| Web 听写历史：批量操作 | 听写历史 · 已选择 %d 条 · 选择全部 %d 条 · 移到项目… · 删除 · 取消选择 · 删除 %d 条听写？ | Dictation History · %d selected · Select all %d · Move to Project… · Delete · Deselect All · Delete %d dictations? |
| 日报与全景 | 项目全景 · 刷新全景 · 刷新日报 · 历史背景 · 今日进展 · 详细记录 | Project Overview · Refresh Overview · Refresh Report · Background · Today · Details |
| 项目笔记列表 | 项目笔记 · 删除笔记 | Project Notes · Delete Note |
| 没有 Hindsight | 记忆引擎未启用，暂时无法生成项目全景。 | The memory engine is off, so there's no project overview yet. |
| 存档提示（补半句） | 听写、截图、语音备注和录屏会保存到团队云存储，团队管理员可以查看。 | Dictations, snaps, voice notes and recordings are saved to your team's cloud storage, where your team admin can see them. |

---

## 10. 上线方式

- 线上尚未正式投产：**不做数据迁移、不兼容旧客户端**。改写迁移脚本为最终结构，部署 1.5.0 服务端前清空测试服务器的 PostgreSQL 与 Hindsight（执行前须 founder 确认），步骤见 [docs/release/team-cloud-reset.md](../release/team-cloud-reset.md)。
- 客户端本机的听写历史原样保留，显示为「未归类」，不补传到新服务器。

### 10.1 分票实施中的过渡状态（#6 拆掉团队池之后）

#6 已删除 `user_memory_prefs`、团队记忆库 `team_workspace`、`X-*-Team-Eligible` / `X-*-Team-Exclude-Reason` 请求头和各端的团队动态开关、App 黑名单与「纳入团队动态 / 设为仅自己可见」。在后续票合入前，以下是有意保留的过渡状态，不是终态：

- 听写已按当前项目归类（#8），可以在两端的听写历史里移动（#10，§3.3），按 App 切换当前项目的规则也已由 #16 补上（§4）。
- 事项已按 §3.2 第 4 条进入项目库与 `shared_items`（#9），`recall_memory` 已是 `mine` | `project` | `all`。删除项目时把事项重同步到 `shared_items`、清掉项目库已由 #15 补上（§3.3 删除项目）。
- 团队日报与 `get_team_daily_report` 已由 #11 删除，换成项目日报（§6.1）；下一轮按内容时间更新今日日报、定稿昨日日报。
- 删除听写时保留 `project_id` 与 `project_memory_status`，`project_summary` / `project_doc_id` 清空，并记一条 `delete` 事件；项目库里的文档在下一轮由事件消费者撤回（#10），个人库里的文档仍在删除时立即撤回。
- 事件消费者（#10）更新记忆库、重算受影响日期的日报并按引用级联下游（#12，§6.1），同时在同一事务里为全景写上 `needs_full_rebuild` 与 `dirty_dates`；全景每日刷新、手动刷新、Web 卡片与 MCP `get_project_overview` 已由 #14 接上（§6.2）。
- 管理后台接口与界面（所有项目、日报、全景、笔记、按项目筛选语音资产与录音下载，及任意/全部已开启项目的刷新）以及两端存档提示的「团队管理员可以查看」已由 #18 接上（§1.4、§7.2、§7.3）；成员接口与 MCP 全程无管理员旁路。
- 三个 PR 依次合入 `dev`：① 服务端 + MCP → ② Web → ③ macOS 与 Windows/Linux 客户端；每个阶段用 `dev-build.yml` 出测试包。三个都合入后，`dev` → `main` 统一发 **1.5.0**。
