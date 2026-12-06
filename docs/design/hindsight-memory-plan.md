# 全项目制实施计划（1.5.0）

设计以 [hindsight-memory.md](hindsight-memory.md) 为准，术语见 [GLOSSARY.md](../../GLOSSARY.md)，取舍见 [ADR 0001](../adr/0001-project-centric-memory.md)。本文件只说"按什么顺序改哪些地方、怎么验证"，三个 PR 全部合入 `dev` 后可删除。

不做数据迁移、不兼容旧客户端：迁移脚本直接改写，测试服务器按 [team-cloud-reset.md](../release/team-cloud-reset.md) 清空（执行前须 founder 确认）。

---

## PR 1：服务端 + MCP（`server/`）

### 1.1 数据库（改写 `0001_init.sql`、`0003_hindsight_memory.sql`）
- `projects`：`visibility IN ('public','invite_only','private')`，加 `daily_report_enabled`、`overview_enabled`。
- 删 `user_memory_prefs`；`voice_assets` 的 `team_*` 改为 `project_id` + `project_memory_status`（默认 `unassigned`）/ `project_summary` / `project_doc_id`，去掉 `team_exclude_reason`。
- `daily_reports` 只剩项目日报（`project_id NOT NULL`，`UNIQUE (project_id, report_date)`，加 `summary_text`、`highlights_json`、`referenced_dates`、`source_watermark`）。
- 新表：`daily_report_references`、`project_report_events`（`subject_type` + `event_type ∈ move_in/move_out/change/delete`）、`memory_notes`、`mental_model_states`（主键 `project_id`，含 `source_watermark`）、`vocab_term_sources`。

### 1.2 权限（`internal/collab`）
- `ResolveProjectAccess`：owner → Owner；`public` → Write；`invite_only` → 查 `project_shares`；`private` → None。不认 `role = 'admin'`。
- `AddProjectShare` / `RemoveProjectShare` 不再改 `visibility`。
- `CreateProject` / `UpdateProject`：`visibility` 与两个开关（仅 owner）；扩大可见范围时返回 `409 confirm_required` + 受影响条数，带 `confirm: true` 才执行。
- `UpdateItem` 改 `project_id`：要求事项 owner 或原项目 owner，且对目标项目有写权限。
- `DeleteProject`：按设计 §3.3 第 3 条，听写与事项回到未归类，软删笔记，清日报/引用/事件/全景状态/邀请，提交后把移出的事项逐条同步（有定向分享的进 `shared_items`），并经 `SetProjectDeletedHook` 入队 `memory.PurgeProject`。
- 事项新建、修改、移动、删除写 `project_report_events`（`ProjectEventHook`）。

### 1.3 听写（`internal/assets`、`internal/proxy`）
- 删 `prefs.go` 及其路由；删 `X-*-Team-Eligible`、`X-*-Team-Exclude-Reason` 请求头的处理。
- Proxy 读 `X-Blurt-Project-Id` / `X-Yapper-Project-Id`；`FinalizeInput.ProjectID`；无写权限或项目不存在按未归类保存，不阻塞。
- `PATCH /api/v1/assets/voice/{take_id}`：仅说话人；移入项目要写权限，移到未归类永远允许；重置 `project_memory_status`、清 `project_summary` / `project_doc_id`；写 `move_out` / `move_in` 事件。
- 删除听写：照旧即时销毁 + 墓碑，曾进入项目则写 `delete` 事件。
- `GET /api/v1/assets/voice` 返回 `project_id`、`project_name`、`project_memory_status`、`project_summary`。

### 1.4 记忆（`internal/memory`）
- `client.go`：Mental Model 的 create / get / refresh(mode) / clear；`DeleteBank`（库不存在视为成功，不支持时返回 `ErrBankDeleteUnsupported`）、`ListDocumentIDs`（分页列文档，供逐文档删）。
- `service.go`：删 `TeamBankID`；`ProjectBankID(pid)`、`SharedItemsBankID`；项目轨按 `(user_id, project_id)` 聚合、轻度过滤写 `project_{pid}`；`SyncItem` 跟随项目，不在公开项目里且有定向分享的进 `shared_items`；`SaveMemoryNote(scope="project")` 同时写 `memory_notes` 与项目库；`RecallMemory` 的 `scope` 只认 `mine/project/all`；`PurgeProject`（清空全景、删库或逐文档删、写 `projects.memory_purged_at`）与 `PurgeDeletedProjects`（每轮定时任务重试）。
- 删 `MigrateLegacyProjectNotes` 这类迁移代码（不需要）。

### 1.5 热词（`internal/vocab`）
- 团队热词只从 `public` 项目提取，写 `vocab_term_sources`；每晚按当前公开项目重算，来源全部不公开的词从团队词表移除。
- 个人热词：归到项目的听写从项目轨过滤调用得到候选词；未归类的听写在个人轨写入后另做一次只提热词的调用（`memory.extractPersonalVocab`）。钩子 `CandidateVocabHook(ctx, uid, projectID, terms)`：`projectID` 只在词出现在被保留的片段里时给出，否则为空（只进个人热词）。
- 每晚重算是 `scheduler.Tick` 里单独的一步（`Scheduler.SetTeamVocab` 注入 `vocab.Service.RecomputeTeamVocab`）。

### 1.6 日报与全景（`internal/reports`，新增 `overview.go`）
- `RecordProjectEvent`、`ProcessPendingEvents(ctx, projectID?)`：按项目、按日期升序合并消费，更新记忆文档、标记全景、重算日报并级联下游。
- `GenerateProjectDailyReport`：时间线 + 克制归并 + 历史日报候选；校验 `referenced_report_dates` 后写 `daily_report_references`；定稿时写或删 `daily_report:{date}`。
- `regenerateAndCascade`：按日期升序，只在上游内容变化时继续向下游传播。实现（#12）在 `reports/cite.go`：候选、引用校验、`daily_report_references` 与级联；`ProcessPendingEvents(ctx, projectID, now)` 在标 `processed` 前重算受影响日期，`UpdateReports` / `FinalizeReports` 也带 `now`，内容变了同样级联。
- 调度：每 30 分钟只处理有新内容或事件的项目（比较 `source_watermark`）；02:00 定稿时没有内容的项目不出日报；全景每日刷新：没变化整个跳过 → 四类内容全空则 clear → `needs_full_rebuild` 或满 7 天则 full → 否则 delta。
- 一轮的入口在 `internal/scheduler`：`Tick(ctx, now)` 按给定时间跑一轮，生产循环每 30 分钟用真实时间调它；后续的事件消费、全景每日刷新、每晚团队热词重算都加进 `Tick`，测试用它模拟时间点。
- 查询只读；刷新接口：成员入口仅项目 owner（不传 `project_id` 时刷新自己 owner 且已开启的项目）。
- 项目笔记：`GET /api/v1/projects/{id}/notes`、`DELETE …/notes/{note_id}`（作者或项目 owner，写 `delete` 事件）。

### 1.7 管理后台接口（`/api/v1/admin/*`）
- 语音资产保留原文与录音下载，新增按项目筛选。
- 新增：`GET /api/v1/admin/projects`、`/admin/reports/daily`、`/admin/reports/overview`、`/admin/projects/{id}/notes`，`POST /admin/reports/daily/refresh`、`/admin/reports/overview/refresh`。

### 1.8 MCP（`internal/mcp/server.go`）
- `list_projects` 返回三种可见性与两个开关；`get_project_daily_report`、`get_project_overview`（不传 `project_id` 返回所有可访问且已开启的项目）；`recall_memory` scope 为 `mine/project/all`；删 `get_team_daily_report`。全部按调用者成员权限，管理员无例外。

### 1.9 验证
- `cd server && go test ./...`，重点覆盖：
  - 三种可见性 × owner / 受邀读 / 受邀写 / 其他成员 / 管理员（成员接口）的读写结果；切换可见性后 `project_shares` 生效与恢复；扩大可见范围需要确认。
  - 移动权限：说话人以外不能移动听写；失去项目权限后仍能移到未归类；非事项 owner、非项目 owner 的写者不能移动事项。
  - 事件只在定时任务或手动刷新时消费；级联 D1 → D2 → D3；内容没变时不向下游传播。
  - 30 分钟一轮跳过无变化项目；全景无变化跳过（满 7 天也跳过）；仅剩笔记时 full 而不 clear；全部清空才 clear。
  - 删除项目后听写和事项回到未归类、定向分享仍可检索、项目库被清理。
  - 管理员：成员接口和 MCP 读不到私有项目；`/admin/*` 能读能刷新。
  - 团队热词：公开 → 私有后，次日重算移除只来自该项目的词。
  - 没有 Hindsight：日报（含引用与级联）照常，全景返回 `degraded: true`。

---

## PR 2：Web（`web/apps/admin`）

- `api.ts`：新类型（`visibility` 三种、两个开关、`DailyReportData.referenced_dates/highlights/summary`、`ProjectOverviewData`、笔记）；成员与 `/admin/*` 两组调用。
- `App.tsx` 项目设置：可见性三选一、两个开关、只有邀请制显示成员管理、扩大可见范围的确认弹窗。
- `DailyReportsSection.tsx`：项目选择器；全景卡片；日报区分「历史背景」「今日进展」、标出引用日期、折叠「详细记录」；刷新按钮只对该项目 owner 显示。
- 项目笔记只读列表（作者或 owner 可删）。
- 管理后台页面：所有项目的日报 / 全景 / 笔记与刷新；`AdminAssetsSection.tsx` 加项目筛选、字段改名。
- 验证：`cd web && pnpm --filter @yapper/admin build`，`api.test.ts` 补新调用。

---

## PR 3：客户端

### macOS（`skills/blurt/recorder/macos/Sources/`）
- `BlurtCore/Projects/Projects.swift`（`ProjectStore`）：当前项目即听写的项目；新增应用指定项目、上次项目与前台切换时的选择规则（设计 §4.2）。
- 听写链路（`Capture/Dictation/*`、`DictationCloud` 一带）：请求带 `X-Blurt-Project-Id`，finalize 带 `project_id`；去掉 team eligible / exclude 请求头。
- `TeamModels.swift` / `TeamAPI.swift` / `TeamSyncStore`：三种可见性、两个开关、听写移动接口。删 `TeamMemoryStore.swift` 中的团队动态开关与黑名单。
- 浮窗 / 灵动岛（`Capture/Island/*`）与菜单栏：显示并切换当前项目。
- `Settings/DictationPane.swift`：「使用该 App 上次选择的项目」与「按应用指定项目」，删旧的团队动态与黑名单界面；`ProjectsPane.swift`：可见性三选一与两个开关。
- 听写历史（`BlurtCore/DictationHistory.swift` 及其视图）：显示所属项目、「移动到项目…」、「未计入项目日报」。
- 登录团队的存档提示补"团队管理员可以查看"。

### Windows / Linux（`apps/desktop/` + `web/apps/desktop/` + `web/apps/overlays/`）
- `projects.rs`（`Registry.current`）同上实现选择规则；`dictation/memory_prefs.rs` 改为本机应用指定项目与上次项目（删团队动态与黑名单）。
- `dictation/team_asr.rs`、`flow.rs`：带 `project_id`；`history.rs` / `commands.rs`：`move_dictation_project`。
- `island.rs`、`tray.rs`、`web/apps/overlays/src/island.ts`：显示并切换当前项目。
- `DictationSettings.tsx`、`DictationView.tsx`、项目设置相关组件：同 macOS。
- 验证：`cd apps/desktop/src-tauri && cargo test`；`cd web && pnpm --filter @yapper/desktop build && pnpm --filter @yapper/overlays build`。

### 两端共同的手动验证
- Cursor 里切到项目 A → 切到未指定的终端（保持 A）→ 切到指定为「未归类」的微信（未归类）→ 切回 Cursor：开了「上次项目」时回到 A。
- 重启后当前项目不变；当前项目被删或失去写权限时显示并按未归类保存。
- `gh workflow run dev-build.yml --ref dev -f platform=all` 出测试包。

---

## 文案

每个 PR 中涉及文案的部分：`python3 tools/copy-check.py` 逐行处理 → 交独立 copy-judge 子代理（附 [copy.md](copy.md) 与本次约定的术语：项目、公开 / 仅受邀成员 / 仅自己、未归类、移动、当前项目、项目日报、项目全景、项目笔记）→ 修到没有严重问题 → 列新旧对照给 founder 确认后再合。`copy.md` 术语表同步更新（含「共享项目 / Shared Projects」侧栏项在新模型下的叫法）。

## 发版

PR 1 → PR 2 → PR 3 依次合入 `dev`；全部合入后 `dev` → `main` 发 1.5.0；部署前按 reset 文档清空测试服务器（先问 founder）。
