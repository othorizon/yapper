package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/memory"
)

const (
	// OverviewModelID is the Hindsight mental model ID maintained inside project_{pid}.
	OverviewModelID = "overview"

	// OverviewInsufficientMarker is emitted by the overview prompt when a project only
	// has sparse or fragmented records that do not support a macro-level overview.
	// QueryOverview normalizes it to an empty string so callers never see the sentinel,
	// and subsequent refreshes force a full rebuild instead of running delta ops on it.
	OverviewInsufficientMarker = "[[NO_OVERVIEW]]"

	// OverviewFullRebuildInterval is how long a delta overview runs before a changed
	// project does a periodic full rebuild to clear drift (design §6.2).
	OverviewFullRebuildInterval = 7 * 24 * time.Hour

	overviewDisabledNotice    = "Project overview is not enabled for this team."
	overviewUnreachableNotice = "Project overview is temporarily unavailable."
)

// ErrOverviewOff is returned when the caller asks for a project whose overview is off.
var ErrOverviewOff = errors.New("project overview is off for this project")

// ErrOverviewDegraded marks an overview refresh that could not talk to Hindsight.
var ErrOverviewDegraded = errors.New("project overview memory engine degraded")

// ProjectOverview is one project's standing overview and its refresh state.
type ProjectOverview struct {
	ProjectID         string     `json:"project_id"`
	ProjectName       string     `json:"project_name"`
	Permission        string     `json:"permission"` // "owner" | "write" | "read"
	Content           string     `json:"content"`
	LastRefreshedAt   *time.Time `json:"last_refreshed_at,omitempty"`
	LastFullRebuildAt *time.Time `json:"last_full_rebuild_at,omitempty"`
	LastRefreshMode   string     `json:"last_refresh_mode,omitempty"` // "" | "delta" | "full" | "clear"
	NeedsFullRebuild  bool       `json:"needs_full_rebuild,omitempty"`
	DirtyDates        []string   `json:"dirty_dates,omitempty"`
	Degraded          bool       `json:"degraded,omitempty"`
	DegradedReason    string     `json:"degraded_reason,omitempty"` // "" | "disabled" | "unreachable"
	Notice            string     `json:"notice,omitempty"`
}

// OverviewQueryResponse is returned by GET /api/v1/reports/overview,
// POST /api/v1/reports/overview/refresh, and MCP get_project_overview.
type OverviewQueryResponse struct {
	ProjectID      string            `json:"project_id,omitempty"`
	Degraded       bool              `json:"degraded,omitempty"`
	DegradedReason string            `json:"degraded_reason,omitempty"` // "" | "disabled" | "unreachable"
	Notice         string            `json:"notice,omitempty"`
	Projects       []ProjectOverview `json:"projects"`
}

type overviewProject struct {
	ID   string
	Name string
}

type overviewState struct {
	LastRefreshedAt   *time.Time
	LastFullRebuildAt *time.Time
	LastRefreshMode   string
	SourceWatermark   *time.Time
	NeedsFullRebuild  bool
	DirtyDates        []string
	LastError         string
	UpdatedAt         *time.Time
}

type overviewSignals struct {
	HasContent bool
	Watermark  *time.Time
}

func overviewMentalModelRequest(projectID, projectName string) memory.CreateMentalModelRequest {
	name := "项目全景"
	if strings.TrimSpace(projectName) != "" {
		name = strings.TrimSpace(projectName) + " · 项目全景"
	}
	return memory.CreateMentalModelRequest{
		ID:          OverviewModelID,
		Name:        name,
		SourceQuery: overviewSourceQuery(projectName),
		Tags:        []string{"project:" + projectID},
		MaxTokens:   2048,
		Trigger: memory.MentalModelTrigger{
			Mode:                      "delta",
			RefreshAfterConsolidation: false,
			ExcludeMentalModels:       true,
		},
	}
}

func overviewSourceQuery(projectName string) string {
	var head string
	if strings.TrimSpace(projectName) != "" {
		head = fmt.Sprintf("为项目「%s」生成全局视角的项目全景。", strings.TrimSpace(projectName))
	} else {
		head = "生成该项目的全局视角项目全景。"
	}
	return head + `
【第一步：准入判断（宁缺毋滥）】
检索项目记忆后，先判断是否具备提炼全局全景的充分依据：
- 若记忆主要是零散提问、临时测试、单点排查、工具/环境检查或彼此割裂的片段（例如仅一两天的零星会话），既未形成持续推进的项目主线，也缺少明确的架构/阶段性项目笔记：
  → **严禁为了凑内容而陈列流水，或把零散记录拔高包装成“主线/风险/规划”**。
  → 仅输出单独一行 ` + "`" + OverviewInsufficientMarker + "`" + `，不要输出标题或任何解释。

【第二步：仅在依据充分时，输出高空全局视角的精炼概览】
读者是项目负责人与核心成员，需要一眼看懂项目大方向、关键隐患与规划建议；日常明细留在项目日报，不要搬进全景。

按以下三个板块输出（**每块均可选**；若某板块缺乏大层面依据，直接省略，绝不凑数）：

## 项目大方向概述
先用 1 句话概括项目当前所处整体阶段与核心重心；再提炼 **2–4 条** 一级业务/产品/技术主线（每条 1 句话，30–60 字，将同类需求与讨论收束为大方向及当前态势）。

## 风险预警
只写 **1–3 条** 影响核心目标、用户留存、关键交付或主链路稳定性的**系统性/结构性风险**（每条 1 句话点明实质与影响）。无系统性风险则省略本节。

## 规划建议
基于已有主线与暴露出的短板，给出 **1–3 条** 聚焦、可落地的优先级收口或验证建议（每条 1 句话，紧扣项目事实，不凭空编造未出现的产品设想）。依据不足则省略本节。

【硬性约束】
1. **严禁拔高与凑数**：绝不把单句话、单次提问、单次测试、命名讨论或偶发故障包装成“核心主线”“系统风险”或“规划建议”。
2. **严禁流水账与实现细节**：不按日期罗列动态，不逐条列出具体按钮/卡片文案、表单增删改查字段、样式像素、实现参数（如具体天数/秒数/编号）、个人逐条发言、工单号或一次性临时操作。
3. **忽略无关噪声**：若记忆库中混入明显属于其他工具或个人临时排查的孤立片段，直接忽略。
4. **禁止元说明**：不输出“说明与覆盖范围”“证据边界”“口径说明”“本全景依据……”等自我解释段落，直接输出正文。
5. **精炼易读**：全文控制在 **400–750 字**，高信息密度，避免重复。`
}

// normalizeOverviewContent hides the insufficient-signal sentinel (including
// whitespace or backtick-wrapped variants) so callers see an empty overview
// rather than internal marker text.
func normalizeOverviewContent(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	unwrapped := strings.TrimSpace(strings.Trim(trimmed, "`"))
	if strings.EqualFold(unwrapped, OverviewInsufficientMarker) {
		return ""
	}
	upper := strings.ToUpper(trimmed)
	markerUpper := strings.ToUpper(OverviewInsufficientMarker)
	if idx := strings.Index(upper, markerUpper); idx >= 0 {
		rest := strings.TrimSpace(strings.Trim(trimmed[:idx]+trimmed[idx+len(OverviewInsufficientMarker):], "`#*- \t\r\n"))
		if len([]rune(rest)) < 40 {
			return ""
		}
	}
	return trimmed
}

func overviewModelNeedsSync(existing *memory.MentalModel, desired memory.CreateMentalModelRequest) bool {
	if existing == nil {
		return true
	}
	if strings.TrimSpace(existing.Name) != strings.TrimSpace(desired.Name) {
		return true
	}
	if strings.TrimSpace(existing.SourceQuery) != strings.TrimSpace(desired.SourceQuery) {
		return true
	}
	if !slices.Equal(existing.Tags, desired.Tags) {
		return true
	}
	if existing.MaxTokens != 0 && existing.MaxTokens != desired.MaxTokens {
		return true
	}
	if existing.Trigger != nil {
		if strings.TrimSpace(existing.Trigger.Mode) != desired.Trigger.Mode ||
			existing.Trigger.RefreshAfterConsolidation != desired.Trigger.RefreshAfterConsolidation ||
			existing.Trigger.ExcludeMentalModels != desired.Trigger.ExcludeMentalModels {
			return true
		}
	}
	return false
}

// EnsureOverview makes sure projectID has a mental_model_states row and, when
// Hindsight is enabled, creates the "overview" mental model in project_{pid}
// (delta mode, refresh_after_consolidation=false). Errors are logged and recorded
// in mental_model_states.last_error so toggling the switch still succeeds when
// Hindsight is temporarily unreachable.
func (s *Service) EnsureOverview(ctx context.Context, projectID, projectName string) {
	if strings.TrimSpace(projectID) == "" {
		return
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO mental_model_states (project_id, model_id, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (project_id) DO NOTHING
	`, projectID, OverviewModelID); err != nil {
		s.logger.Warn("ensure mental_model_states row failed", "project_id", projectID, "err", err)
		return
	}
	if s.memory == nil || !s.memory.Enabled() {
		return
	}
	if err := s.memory.Client().CreateMentalModel(ctx, memory.ProjectBankID(projectID), overviewMentalModelRequest(projectID, projectName)); err != nil {
		s.logger.Warn("create hindsight overview mental model failed", "project_id", projectID, "err", err)
		s.recordOverviewError(ctx, projectID, err)
		return
	}
	s.recordOverviewError(ctx, projectID, nil)
}

// markOverviewNeedsRebuildTx marks projectID's overview for a full rebuild and
// merges dirtyDates (sorted, deduplicated) inside an open transaction.
func markOverviewNeedsRebuildTx(ctx context.Context, tx pgx.Tx, projectID string, dirtyDates []string) error {
	var existingBuf []byte
	err := tx.QueryRow(ctx, `
		SELECT dirty_dates FROM mental_model_states WHERE project_id = $1 FOR UPDATE
	`, projectID).Scan(&existingBuf)
	var merged []string
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if len(existingBuf) > 0 {
		_ = json.Unmarshal(existingBuf, &merged)
	}
	for _, d := range dirtyDates {
		d = strings.TrimSpace(d)
		if d != "" && !slices.Contains(merged, d) {
			merged = append(merged, d)
		}
	}
	slices.Sort(merged)
	if merged == nil {
		merged = []string{}
	}
	mergedJSON, _ := json.Marshal(merged)
	_, err = tx.Exec(ctx, `
		INSERT INTO mental_model_states (project_id, model_id, needs_full_rebuild, dirty_dates, updated_at)
		VALUES ($1, $2, true, $3, clock_timestamp())
		ON CONFLICT (project_id) DO UPDATE SET
			needs_full_rebuild = true,
			dirty_dates = EXCLUDED.dirty_dates,
			updated_at = GREATEST(clock_timestamp(), mental_model_states.updated_at + interval '1 microsecond')
	`, projectID, OverviewModelID, mergedJSON)
	return err
}

// QueryOverview reads standing project overviews userID can access. With projectID
// it requires read access and overview_enabled; without, it returns every readable
// project whose overview is on. Strictly read-only: never triggers a refresh.
func (s *Service) QueryOverview(ctx context.Context, userID uuid.UUID, projectID string) (*OverviewQueryResponse, error) {
	projects, err := s.collab.ListProjects(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.queryOverviewForProjects(ctx, projects, projectID, collab.ErrForbidden)
}

// QueryOverviewAdmin reads standing project overviews across all projects
// regardless of visibility for the admin console (GET /api/v1/admin/reports/overview).
// Strictly read-only: never triggers a refresh.
func (s *Service) QueryOverviewAdmin(ctx context.Context, projectID string) (*OverviewQueryResponse, error) {
	projects, err := s.collab.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	return s.queryOverviewForProjects(ctx, projects, projectID, collab.ErrNotFound)
}

func (s *Service) queryOverviewForProjects(ctx context.Context, projects []collab.Project, projectID string, missingErr error) (*OverviewQueryResponse, error) {
	projectID = strings.TrimSpace(projectID)
	var targets []collab.Project
	for _, pr := range projects {
		if projectID != "" && pr.ID != projectID {
			continue
		}
		if projectID != "" && !pr.OverviewEnabled {
			return nil, ErrOverviewOff
		}
		if pr.OverviewEnabled {
			targets = append(targets, pr)
		}
	}
	if projectID != "" && len(targets) == 0 {
		return nil, missingErr
	}

	out := &OverviewQueryResponse{
		ProjectID: projectID,
		Projects:  make([]ProjectOverview, 0, len(targets)),
	}
	if len(targets) == 0 {
		if s.memory == nil || !s.memory.Enabled() {
			out.Degraded = true
			out.DegradedReason = "disabled"
			out.Notice = overviewDisabledNotice
		}
		return out, nil
	}

	ids := make([]string, len(targets))
	for i, pr := range targets {
		ids[i] = pr.ID
	}
	states, err := s.loadOverviewStates(ctx, ids)
	if err != nil {
		return nil, err
	}

	if s.memory == nil || !s.memory.Enabled() {
		out.Degraded = true
		out.DegradedReason = "disabled"
		out.Notice = overviewDisabledNotice
		for _, pr := range targets {
			st := states[pr.ID]
			out.Projects = append(out.Projects, ProjectOverview{
				ProjectID:         pr.ID,
				ProjectName:       pr.Name,
				Permission:        pr.Permission,
				LastRefreshedAt:   st.LastRefreshedAt,
				LastFullRebuildAt: st.LastFullRebuildAt,
				LastRefreshMode:   st.LastRefreshMode,
				NeedsFullRebuild:  st.NeedsFullRebuild,
				DirtyDates:        st.DirtyDates,
				Degraded:          true,
				DegradedReason:    "disabled",
				Notice:            overviewDisabledNotice,
			})
		}
		return out, nil
	}

	for _, pr := range targets {
		st := states[pr.ID]
		po := ProjectOverview{
			ProjectID:         pr.ID,
			ProjectName:       pr.Name,
			Permission:        pr.Permission,
			LastRefreshedAt:   st.LastRefreshedAt,
			LastFullRebuildAt: st.LastFullRebuildAt,
			LastRefreshMode:   st.LastRefreshMode,
			NeedsFullRebuild:  st.NeedsFullRebuild,
			DirtyDates:        st.DirtyDates,
		}
		mm, err := s.memory.Client().GetMentalModel(ctx, memory.ProjectBankID(pr.ID), OverviewModelID)
		switch {
		case err == nil && mm != nil:
			po.Content = normalizeOverviewContent(mm.Content)
		case errors.Is(err, memory.ErrMentalModelNotFound):
			// Not created or refreshed yet; not degraded.
		case err != nil:
			po.Degraded = true
			po.DegradedReason = "unreachable"
			po.Notice = overviewUnreachableNotice
			out.Degraded = true
			out.DegradedReason = "unreachable"
			out.Notice = overviewUnreachableNotice
		}
		out.Projects = append(out.Projects, po)
	}
	return out, nil
}

// RefreshDailyOverviews is the scheduler's daily overview step (run after 02:00
// report finalization). Every overview-enabled project has its pending events
// consumed first, is skipped if nothing changed since its last refresh (even after
// 7 days), is cleared when all four content kinds are empty, does a full rebuild
// when needs_full_rebuild is set or 7 days have passed since last_full_rebuild_at,
// and otherwise does a delta refresh.
func (s *Service) RefreshDailyOverviews(ctx context.Context, now time.Time) error {
	return s.RefreshDailyOverviewsSkipping(ctx, now, nil)
}

// RefreshDailyOverviewsSkipping runs RefreshDailyOverviews while skipping any
// project whose ID is in skipProjectIDs (e.g. projects whose report finalization
// failed earlier in the same scheduler round).
func (s *Service) RefreshDailyOverviewsSkipping(ctx context.Context, now time.Time, skipProjectIDs map[string]bool) error {
	if s.memory == nil || !s.memory.Enabled() {
		return nil
	}
	list, err := s.overviewEnabledProjects(ctx, nil)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range list {
		if skipProjectIDs[p.ID] {
			continue
		}
		if _, err := s.ProcessPendingEvents(ctx, p.ID, now); err != nil {
			s.logger.Warn("consume events before daily overview failed", "project", p.ID, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
			continue
		}
		if err := s.refreshOneOverview(ctx, p, now, false); err != nil {
			s.logger.Warn("daily project overview refresh failed", "project", p.ID, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
}

// RefreshOverview is a member's manual overview refresh (project owner only).
// With projectID the caller must own it and its overview must be on; without, it
// refreshes every project the caller owns whose overview is on (or returns
// ErrNotOwner if there is none). Pending events are consumed first; the
// no-change skip rule does not apply.
func (s *Service) RefreshOverview(ctx context.Context, userID uuid.UUID, projectID string, now time.Time) ([]string, error) {
	var targets []overviewProject
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
		if err != nil || !acc.IsOwner() {
			return nil, notOwnerError("only the project owner can refresh its overview")
		}
		var p overviewProject
		var on bool
		if err := s.pool.QueryRow(ctx, `
			SELECT id, name, overview_enabled FROM projects WHERE id = $1 AND deleted_at IS NULL
		`, projectID).Scan(&p.ID, &p.Name, &on); err != nil {
			return nil, err
		}
		if !on {
			return nil, ErrOverviewOff
		}
		targets = []overviewProject{p}
	} else {
		list, err := s.overviewEnabledProjects(ctx, &userID)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, notOwnerError("no owned project has overview enabled")
		}
		targets = list
	}

	return s.refreshOverviewTargets(ctx, targets, now)
}

// RefreshOverviewAdmin is the admin console's manual overview refresh. With
// projectID it refreshes that project regardless of owner or visibility (404 if
// missing, 409 if overview is off); without, it refreshes every live project
// whose overview is on. Pending events are consumed first; the no-change skip
// rule does not apply.
func (s *Service) RefreshOverviewAdmin(ctx context.Context, projectID string, now time.Time) ([]string, error) {
	var targets []overviewProject
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		var p overviewProject
		var on bool
		err := s.pool.QueryRow(ctx, `
			SELECT id, name, overview_enabled FROM projects WHERE id = $1 AND deleted_at IS NULL
		`, projectID).Scan(&p.ID, &p.Name, &on)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, collab.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if !on {
			return nil, ErrOverviewOff
		}
		targets = []overviewProject{p}
	} else {
		list, err := s.overviewEnabledProjects(ctx, nil)
		if err != nil {
			return nil, err
		}
		targets = list
	}
	return s.refreshOverviewTargets(ctx, targets, now)
}

func (s *Service) refreshOverviewTargets(ctx context.Context, targets []overviewProject, now time.Time) ([]string, error) {
	if len(targets) == 0 {
		return []string{}, nil
	}
	if s.memory == nil || !s.memory.Enabled() {
		// Still consume pending events (updates daily reports in DB) before reporting degraded.
		for _, p := range targets {
			_, _ = s.ProcessPendingEvents(ctx, p.ID, now)
		}
		return nil, ErrOverviewDegraded
	}

	ids := make([]string, 0, len(targets))
	var errs []error
	for _, p := range targets {
		if _, err := s.ProcessPendingEvents(ctx, p.ID, now); err != nil {
			if errors.Is(err, memory.ErrUnavailable) {
				errs = append(errs, fmt.Errorf("project %s: %w: %v", p.ID, ErrOverviewDegraded, err))
			} else {
				errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
			}
			continue
		}
		if err := s.refreshOneOverview(ctx, p, now, true); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", p.ID, err))
			continue
		}
		ids = append(ids, p.ID)
	}
	return ids, errors.Join(errs...)
}

func (s *Service) refreshOneOverview(ctx context.Context, p overviewProject, now time.Time, force bool) error {
	if s.memory == nil || !s.memory.Enabled() {
		if force {
			return ErrOverviewDegraded
		}
		return nil
	}
	state, err := s.loadOverviewState(ctx, p.ID)
	if err != nil {
		return err
	}
	if !force && state.LastRefreshedAt != nil && !state.LastRefreshedAt.Before(s.finalizeBoundary(now)) {
		return nil
	}

	sig, err := s.collectOverviewSignals(ctx, p.ID)
	if err != nil {
		return err
	}

	bank := memory.ProjectBankID(p.ID)
	if !sig.HasContent {
		if !force {
			unchanged := !state.NeedsFullRebuild && sameTimePtr(state.SourceWatermark, sig.Watermark)
			if unchanged {
				return nil
			}
		}
		if err := s.memory.Client().ClearMentalModel(ctx, bank, OverviewModelID); err != nil {
			s.recordOverviewError(ctx, p.ID, err)
			return fmt.Errorf("%w: %v", ErrOverviewDegraded, err)
		}
		return s.saveOverviewSuccess(ctx, p.ID, now, "clear", nil, true, state.UpdatedAt)
	}

	desired := overviewMentalModelRequest(p.ID, p.Name)
	specChanged, baselineEmpty, err := s.syncOverviewMentalModel(ctx, bank, desired)
	if err != nil {
		s.recordOverviewError(ctx, p.ID, err)
		return fmt.Errorf("%w: %v", ErrOverviewDegraded, err)
	}

	if !force {
		unchanged := !state.NeedsFullRebuild && !specChanged && sameTimePtr(state.SourceWatermark, sig.Watermark)
		if unchanged {
			return nil
		}
	}

	mode := "delta"
	if state.NeedsFullRebuild || specChanged || baselineEmpty || state.LastFullRebuildAt == nil || !now.Before(state.LastFullRebuildAt.Add(OverviewFullRebuildInterval)) {
		mode = "full"
	}

	_, err = s.memory.Client().RefreshMentalModel(ctx, bank, OverviewModelID, mode)
	if errors.Is(err, memory.ErrMentalModelNotFound) {
		if createErr := s.memory.Client().CreateMentalModel(ctx, bank, desired); createErr != nil {
			s.recordOverviewError(ctx, p.ID, createErr)
			return fmt.Errorf("%w: %v", ErrOverviewDegraded, createErr)
		}
		mode = "full"
		_, err = s.memory.Client().RefreshMentalModel(ctx, bank, OverviewModelID, mode)
	}
	if err != nil {
		s.recordOverviewError(ctx, p.ID, err)
		return fmt.Errorf("%w: %v", ErrOverviewDegraded, err)
	}
	return s.saveOverviewSuccess(ctx, p.ID, now, mode, sig.Watermark, mode == "full", state.UpdatedAt)
}

// syncOverviewMentalModel ensures the bank's overview mental model exists and
// matches desired (name, source_query, tags, max_tokens, trigger). It returns
// specChanged=true when the model was newly created or patched, and
// baselineEmpty=true when the stored content is empty or the insufficient-signal
// sentinel (so the caller avoids running delta ops against an empty/sentinel doc).
func (s *Service) syncOverviewMentalModel(ctx context.Context, bank string, desired memory.CreateMentalModelRequest) (specChanged, baselineEmpty bool, err error) {
	mm, err := s.memory.Client().GetMentalModel(ctx, bank, OverviewModelID)
	if errors.Is(err, memory.ErrMentalModelNotFound) {
		if createErr := s.memory.Client().CreateMentalModel(ctx, bank, desired); createErr != nil {
			return false, false, createErr
		}
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	baselineEmpty = normalizeOverviewContent(mm.Content) == ""
	if overviewModelNeedsSync(mm, desired) {
		tr := desired.Trigger
		if err := s.memory.Client().UpdateMentalModel(ctx, bank, OverviewModelID, memory.UpdateMentalModelRequest{
			Name:        desired.Name,
			SourceQuery: desired.SourceQuery,
			Tags:        desired.Tags,
			MaxTokens:   desired.MaxTokens,
			Trigger:     &tr,
		}); err != nil {
			return false, baselineEmpty, err
		}
		specChanged = true
	}
	return specChanged, baselineEmpty, nil
}

// finalizeBoundary is today's finalize timestamp (YYYY-MM-DD <finalizeHour>:00:00 in team timezone).
func (s *Service) finalizeBoundary(now time.Time) time.Time {
	local := now.In(s.loc)
	return time.Date(local.Year(), local.Month(), local.Day(), s.finalizeHour, 0, 0, 0, s.loc)
}

// collectOverviewSignals checks the four content kinds for projectID:
//  1. included dictations (voice_assets: deleted_at IS NULL, project_memory_status = 'included', project_summary <> '')
//  2. active items (items: deleted_at IS NULL, state <> 'discarded')
//  3. non-empty daily reports (count: content_md <> ''; watermark: status = 'finalized' AND content_md <> '')
//  4. active project notes (memory_notes: deleted_at IS NULL)
func (s *Service) collectOverviewSignals(ctx context.Context, projectID string) (overviewSignals, error) {
	var (
		voiceCount, itemCount, reportCount, noteCount int64
		voiceMax, itemMax, reportMax, noteMax         *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM voice_assets
			 WHERE project_id = $1 AND deleted_at IS NULL
			   AND project_memory_status = 'included' AND project_summary <> ''),
			(SELECT max(updated_at) FROM voice_assets
			 WHERE project_id = $1 AND deleted_at IS NULL
			   AND project_memory_status = 'included' AND project_summary <> ''),
			(SELECT count(*) FROM items
			 WHERE project_id = $1 AND deleted_at IS NULL AND state <> 'discarded' AND project_shared = true),
			(SELECT max(updated_at) FROM items
			 WHERE project_id = $1 AND deleted_at IS NULL AND state <> 'discarded' AND project_shared = true),
			(SELECT count(*) FROM daily_reports
			 WHERE project_id = $1 AND content_md <> ''),
			(SELECT max(updated_at) FROM daily_reports
			 WHERE project_id = $1 AND status = 'finalized' AND content_md <> ''),
			(SELECT count(*) FROM memory_notes
			 WHERE project_id = $1 AND deleted_at IS NULL),
			(SELECT max(updated_at) FROM memory_notes
			 WHERE project_id = $1 AND deleted_at IS NULL)
	`, projectID).Scan(
		&voiceCount, &voiceMax,
		&itemCount, &itemMax,
		&reportCount, &reportMax,
		&noteCount, &noteMax,
	)
	if err != nil {
		return overviewSignals{}, err
	}
	return overviewSignals{
		HasContent: voiceCount+itemCount+reportCount+noteCount > 0,
		Watermark:  maxTimePtr(voiceMax, itemMax, reportMax, noteMax),
	}, nil
}

func (s *Service) saveOverviewSuccess(ctx context.Context, projectID string, now time.Time, mode string, watermark *time.Time, resetFull bool, expectedUpdatedAt *time.Time) error {
	nowUTC := now.UTC()
	if resetFull {
		_, err := s.pool.Exec(ctx, `
			INSERT INTO mental_model_states (
				project_id, model_id, last_refreshed_at, last_full_rebuild_at,
				last_refresh_mode, source_watermark, needs_full_rebuild, dirty_dates,
				last_error, updated_at
			) VALUES ($1, $2, $3, $3, $4, $5, false, '[]'::jsonb, '', clock_timestamp())
			ON CONFLICT (project_id) DO UPDATE SET
				last_refreshed_at = EXCLUDED.last_refreshed_at,
				last_full_rebuild_at = EXCLUDED.last_full_rebuild_at,
				last_refresh_mode = EXCLUDED.last_refresh_mode,
				source_watermark = EXCLUDED.source_watermark,
				needs_full_rebuild = CASE
					WHEN $6::timestamptz IS NOT NULL AND mental_model_states.updated_at = $6::timestamptz
					THEN false
					ELSE mental_model_states.needs_full_rebuild
				END,
				dirty_dates = CASE
					WHEN $6::timestamptz IS NOT NULL AND mental_model_states.updated_at = $6::timestamptz
					THEN '[]'::jsonb
					ELSE mental_model_states.dirty_dates
				END,
				last_error = '',
				updated_at = GREATEST(clock_timestamp(), mental_model_states.updated_at + interval '1 microsecond')
		`, projectID, OverviewModelID, nowUTC, mode, watermark, expectedUpdatedAt)
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mental_model_states (
			project_id, model_id, last_refreshed_at, last_refresh_mode,
			source_watermark, needs_full_rebuild, last_error, updated_at
		) VALUES ($1, $2, $3, $4, $5, false, '', clock_timestamp())
		ON CONFLICT (project_id) DO UPDATE SET
			last_refreshed_at = EXCLUDED.last_refreshed_at,
			last_refresh_mode = EXCLUDED.last_refresh_mode,
			source_watermark = EXCLUDED.source_watermark,
			last_error = '',
			updated_at = GREATEST(clock_timestamp(), mental_model_states.updated_at + interval '1 microsecond')
	`, projectID, OverviewModelID, nowUTC, mode, watermark)
	return err
}

func (s *Service) recordOverviewError(ctx context.Context, projectID string, refreshErr error) {
	msg := ""
	if refreshErr != nil {
		msg = refreshErr.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
	}
	_, _ = s.pool.Exec(ctx, `
		INSERT INTO mental_model_states (project_id, model_id, last_error, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (project_id) DO UPDATE SET
			last_error = EXCLUDED.last_error,
			updated_at = now()
	`, projectID, OverviewModelID, msg)
}

func (s *Service) overviewEnabledProjects(ctx context.Context, ownerID *uuid.UUID) ([]overviewProject, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name FROM projects
		WHERE deleted_at IS NULL AND overview_enabled
		  AND ($1::uuid IS NULL OR owner_id = $1)
		ORDER BY created_at ASC
	`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []overviewProject
	for rows.Next() {
		var p overviewProject
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) loadOverviewState(ctx context.Context, projectID string) (overviewState, error) {
	m, err := s.loadOverviewStates(ctx, []string{projectID})
	if err != nil {
		return overviewState{}, err
	}
	return m[projectID], nil
}

func (s *Service) loadOverviewStates(ctx context.Context, projectIDs []string) (map[string]overviewState, error) {
	out := make(map[string]overviewState, len(projectIDs))
	if len(projectIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT project_id, last_refreshed_at, last_full_rebuild_at, last_refresh_mode,
		       source_watermark, needs_full_rebuild, dirty_dates, last_error, updated_at
		FROM mental_model_states
		WHERE project_id = ANY($1)
	`, projectIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pid      string
			st       overviewState
			dirtyBuf []byte
		)
		if err := rows.Scan(
			&pid, &st.LastRefreshedAt, &st.LastFullRebuildAt, &st.LastRefreshMode,
			&st.SourceWatermark, &st.NeedsFullRebuild, &dirtyBuf, &st.LastError, &st.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if len(dirtyBuf) > 0 {
			_ = json.Unmarshal(dirtyBuf, &st.DirtyDates)
		}
		out[pid] = st
	}
	return out, rows.Err()
}

func maxTimePtr(times ...*time.Time) *time.Time {
	var best *time.Time
	for _, t := range times {
		if t == nil {
			continue
		}
		if best == nil || t.After(*best) {
			cp := *t
			best = &cp
		}
	}
	return best
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}
