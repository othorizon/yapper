import { useEffect, useState } from 'react';
import { liveSelection } from './projectSelection';
import {
  api,
  type DailyReportData,
  type DayReport,
  type ProjectOverviewData,
  type ProjectOverviewRow,
  type ProjectReports,
  type ProjectRow,
  type TeamMember,
} from './api';

export function todayLocalISO(): string {
  const d = new Date();
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

const STATUS_TEXT: Record<string, string> = {
  updating: '更新中',
  finalized: '已定稿',
};

const REFRESH_MODE_TEXT: Record<string, string> = {
  delta: '增量更新',
  full: '全量重建',
  clear: '已清空',
};

export function degradedOverviewMessage(reason?: string): string {
  if (reason === 'unreachable') {
    return '无法连接记忆引擎，暂时无法获取项目全景。';
  }
  return '记忆引擎未启用，暂时无法生成项目全景。';
}

function formatOverviewTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

export function ProjectOverviewCard({
  item,
  canRefresh,
  refreshing,
  busy,
  onRefresh,
}: {
  item: ProjectOverviewRow;
  canRefresh?: boolean;
  refreshing: boolean;
  busy: boolean;
  onRefresh: (projectId: string) => void;
}) {
  const modeLabel = item.last_refresh_mode ? REFRESH_MODE_TEXT[item.last_refresh_mode] || item.last_refresh_mode : '尚未生成';
  const updatedText = formatOverviewTime(item.last_refreshed_at);
  const allowRefresh = canRefresh ?? item.permission === 'owner';

  return (
    <div className="card report-project overview-card">
      <div className="section-head">
        <div className="report-status-line">
          <h3>{item.project_name}</h3>
          <span className="badge">项目全景</span>
          <span className="badge">{modeLabel}</span>
          {updatedText && <span className="muted small">更新于 {updatedText}</span>}
        </div>
        {allowRefresh && (
          <button
            type="button"
            className="btn-secondary small"
            disabled={busy}
            onClick={() => onRefresh(item.project_id)}
          >
            {refreshing ? '正在刷新…' : '刷新全景'}
          </button>
        )}
      </div>
      {item.degraded ? (
        <div className="overview-notice">{degradedOverviewMessage(item.degraded_reason)}</div>
      ) : item.content ? (
        <div className="overview-content">{item.content}</div>
      ) : (
        <p className="muted small">暂无项目全景内容。</p>
      )}
    </div>
  );
}

function DayBlock({ day, showMarkdown }: { day: DayReport; showMarkdown: boolean }) {
  return (
    <div className="report-day">
      <div className="report-status-line">
        <strong>{day.report_date}</strong>
        <span className="badge">{STATUS_TEXT[day.status] || day.status}</span>
      </div>
      {showMarkdown ? (
        <pre className="code-block mt">{day.content_md}</pre>
      ) : (
        <>
          {day.summary && <p className="report-summary">{day.summary}</p>}
          {day.highlights.some((h) => h.history_context) && (
            <div className="report-section-block">
              <h4>历史背景</h4>
              <ul className="report-list">
                {day.highlights
                  .filter((h) => h.history_context)
                  .map((h, idx) => (
                    <li key={`history-${h.source_refs.join(',')}-${idx}`}>
                      <span>{h.history_context}</span>
                      {h.referenced_report_dates && h.referenced_report_dates.length > 0 && (
                        <span className="muted small">（引用 {h.referenced_report_dates.join('、')}）</span>
                      )}
                    </li>
                  ))}
              </ul>
            </div>
          )}
          <div className="report-section-block">
            <h4>今日进展</h4>
            <ul className="report-list">
              {day.highlights.map((h, idx) => (
                <li key={`${h.source_refs.join(',')}-${idx}`}>
                  <span className="report-meta">{[...h.author_names, h.time].filter(Boolean).join(' · ')}</span>
                  {'：'}
                  <span>{h.text}</span>
                  {h.kind === 'linked_thread' && h.evidence_reason && (
                    <div className="muted small">依据：{h.evidence_reason}</div>
                  )}
                </li>
              ))}
            </ul>
          </div>
          <details className="report-details">
            <summary>详细记录</summary>
            <ul className="report-list">
              {day.sections.records.map((r) => (
                <li key={r.ref}>
                  <span className="report-meta">{[r.author_name, r.time].filter(Boolean).join(' · ')}</span>
                  {'：'}
                  <span>{r.text}</span>
                </li>
              ))}
            </ul>
            {day.sections.members.length > 0 && (
              <p className="muted small">
                {day.sections.members.map((m) => `${m.author_name} ${m.records} 条`).join(' · ')}
              </p>
            )}
          </details>
        </>
      )}
    </div>
  );
}

export function ProjectGroup({
  group,
  showMarkdown,
  canRefresh,
  refreshing,
  busy,
  onRefresh,
}: {
  group: ProjectReports;
  showMarkdown: boolean;
  canRefresh?: boolean;
  refreshing: boolean;
  busy: boolean;
  onRefresh: (projectId: string) => void;
}) {
  const allowRefresh = canRefresh ?? group.permission === 'owner';
  return (
    <div className="card report-project">
      <div className="section-head">
        <h3>{group.project_name}</h3>
        {allowRefresh && (
          <button
            type="button"
            className="btn-secondary small"
            disabled={busy}
            onClick={() => onRefresh(group.project_id)}
          >
            {refreshing ? '正在刷新…' : '刷新日报'}
          </button>
        )}
      </div>
      {group.days.length === 0 && <p className="muted small">这段时间没有日报。</p>}
      {group.days.map((d) => (
        <DayBlock key={d.report_date} day={d} showMarkdown={showMarkdown} />
      ))}
    </div>
  );
}

/**
 * Project overviews and daily reports a member can read, grouped by project.
 * Reading never generates or refreshes; only a project's owner sees the refresh buttons.
 */
export function DailyReportsSection({ projects, members }: { projects: ProjectRow[]; members: TeamMember[] }) {
  const [startDate, setStartDate] = useState(todayLocalISO);
  const [endDate, setEndDate] = useState(todayLocalISO);
  const [projectId, setProjectId] = useState('');
  const [member, setMember] = useState('');
  const [report, setReport] = useState<DailyReportData | null>(null);
  const [overview, setOverview] = useState<ProjectOverviewData | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshingReportId, setRefreshingReportId] = useState('');
  const [refreshingOverviewId, setRefreshingOverviewId] = useState('');
  const [error, setError] = useState('');
  const [showMarkdown, setShowMarkdown] = useState(false);

  const selectableProjects = projects.filter((p) => p.daily_report_enabled || p.overview_enabled);
  const reportEnabled = projects.filter((p) => p.daily_report_enabled);
  const overviewEnabled = projects.filter((p) => p.overview_enabled);

  // Projects without a report in the range still get a group, so their owner can refresh them.
  const shownReports = reportEnabled.filter((p) => !projectId || p.id === projectId);
  const shownOverviews = overviewEnabled.filter((p) => !projectId || p.id === projectId);

  async function loadAll() {
    // The filtered project was deleted or turned both switches off: show all projects.
    const live = liveSelection(projectId, selectableProjects, '');
    if (live !== projectId) {
      setProjectId(live);
      return;
    }
    setLoading(true);
    setError('');
    try {
      const selected = projectId ? projects.find((p) => p.id === projectId) : undefined;
      const shouldFetchReport = !selected || selected.daily_report_enabled;
      const shouldFetchOverview = !selected || selected.overview_enabled;

      const [repRes, ovRes] = await Promise.all([
        shouldFetchReport
          ? api.getDailyReport({
              start_date: startDate,
              end_date: endDate,
              project_id: projectId || undefined,
              member: member || undefined,
            })
          : Promise.resolve(null),
        shouldFetchOverview
          ? api.getProjectOverview({
              project_id: projectId || undefined,
            })
          : Promise.resolve(null),
      ]);
      if (repRes) setReport(repRes.report);
      else setReport(null);
      if (ovRes) setOverview(ovRes.overview);
      else setOverview(null);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadAll();
  }, [startDate, endDate, projectId, member, projects]);

  async function handleRefreshReport(id: string) {
    setRefreshingReportId(id);
    setError('');
    try {
      await api.refreshDailyReport({ date: endDate, project_id: id });
      await loadAll();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshingReportId('');
    }
  }

  async function handleRefreshOverview(id: string) {
    setRefreshingOverviewId(id);
    setError('');
    try {
      await api.refreshProjectOverview({ project_id: id });
      await loadAll();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshingOverviewId('');
    }
  }

  const overviewItems: ProjectOverviewRow[] = shownOverviews.map(
    (p) =>
      overview?.projects.find((o) => o.project_id === p.id) ?? {
        project_id: p.id,
        project_name: p.name,
        permission: p.permission,
        content: '',
        degraded: overview?.degraded,
        degraded_reason: overview?.degraded_reason,
        notice: overview?.notice,
      },
  );

  const reportGroups: ProjectReports[] = shownReports.map(
    (p) =>
      report?.projects.find((g) => g.project_id === p.id) ?? {
        project_id: p.id,
        project_name: p.name,
        permission: p.permission,
        days: [],
      },
  );

  return (
    <section>
      <div className="section-head">
        <h2>项目日报与全景</h2>
        <div className="row-actions">
          <button type="button" className="btn-secondary small" onClick={() => setShowMarkdown((v) => !v)}>
            {showMarkdown ? '预览' : 'Markdown 原文'}
          </button>
        </div>
      </div>

      <div className="card">
        <div className="filter-bar">
          <label className="inline-label small muted">
            开始日期
            <input
              type="date"
              value={startDate}
              onChange={(e) => {
                const v = e.target.value;
                setStartDate(v);
                if (v > endDate) setEndDate(v);
              }}
            />
          </label>
          <label className="inline-label small muted">
            结束日期
            <input
              type="date"
              value={endDate}
              onChange={(e) => {
                const v = e.target.value;
                setEndDate(v);
                if (v < startDate) setStartDate(v);
              }}
            />
          </label>
          <select value={projectId} onChange={(e) => setProjectId(e.target.value)}>
            <option value="">全部已开启项目</option>
            {selectableProjects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.key})
              </option>
            ))}
          </select>
          <select value={member} onChange={(e) => setMember(e.target.value)}>
            <option value="">全部成员</option>
            <option value="me">仅看自己</option>
            {members.map((m) => (
              <option key={m.id} value={m.id}>
                {m.display_name || m.email}
              </option>
            ))}
          </select>
        </div>
        {report && (
          <p className="muted small mt">
            {report.start_date === report.end_date ? report.start_date : `${report.start_date} 至 ${report.end_date}`}（
            {report.timezone}）
          </p>
        )}
        {error && <div className="alert-error mt">{error}</div>}
      </div>

      {loading && !report && !overview ? (
        <p className="muted mt">正在加载…</p>
      ) : selectableProjects.length === 0 ? (
        <p className="muted mt">还没有开启项目日报或项目全景的项目。项目 owner 可以在项目设置里打开。</p>
      ) : (
        <>
          {overviewItems.map((item) => (
            <ProjectOverviewCard
              key={`overview-${item.project_id}`}
              item={item}
              refreshing={refreshingOverviewId === item.project_id}
              busy={refreshingOverviewId !== ''}
              onRefresh={(id) => void handleRefreshOverview(id)}
            />
          ))}
          {reportGroups.map((g) => (
            <ProjectGroup
              key={g.project_id}
              group={g}
              showMarkdown={showMarkdown}
              refreshing={refreshingReportId === g.project_id}
              busy={refreshingReportId !== ''}
              onRefresh={(id) => void handleRefreshReport(id)}
            />
          ))}
        </>
      )}
    </section>
  );
}
