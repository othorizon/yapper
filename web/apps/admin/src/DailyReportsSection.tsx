import { useEffect, useState } from 'react';
import { liveSelection } from './projectSelection';
import { formatDateTime, plural, t } from './i18n';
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

const STATUS_KEYS = ['updating', 'finalized'] as const;

function statusLabel(status: string): string {
  return (STATUS_KEYS as readonly string[]).includes(status)
    ? t(`reports.status.${status as (typeof STATUS_KEYS)[number]}`)
    : status;
}

export function degradedOverviewMessage(reason?: string): string {
  if (reason === 'unreachable') {
    return t('reports.overview.unreachable');
  }
  return t('reports.overview.disabled');
}

function formatOverviewTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return formatDateTime(d);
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
  const updatedText = formatOverviewTime(item.last_refreshed_at);
  const allowRefresh = canRefresh ?? item.permission === 'owner';

  return (
    <div className="card report-project overview-card">
      <div className="section-head">
        <div className="report-status-line">
          <h3>{item.project_name}</h3>
          <span className="badge">{t('reports.overview.badge')}</span>
          {updatedText && <span className="muted small">{t('reports.overview.updated_at', { time: updatedText })}</span>}
        </div>
        {allowRefresh && (
          <button
            type="button"
            className="btn-secondary small"
            disabled={busy}
            onClick={() => onRefresh(item.project_id)}
          >
            {refreshing ? t('common_ui.refreshing') : t('reports.overview.refresh')}
          </button>
        )}
      </div>
      {item.degraded ? (
        <div className="overview-notice">{degradedOverviewMessage(item.degraded_reason)}</div>
      ) : item.content ? (
        <div className="overview-content">{item.content}</div>
      ) : (
        <p className="muted small">{updatedText ? t('reports.overview.empty_content') : t('reports.overview.not_generated')}</p>
      )}
    </div>
  );
}

function DayBlock({ day, showMarkdown }: { day: DayReport; showMarkdown: boolean }) {
  return (
    <div className="report-day">
      <div className="report-status-line">
        <strong>{day.report_date}</strong>
        <span className="badge">{statusLabel(day.status)}</span>
      </div>
      {showMarkdown ? (
        <pre className="code-block mt">{day.content_md}</pre>
      ) : (
        <>
          {day.summary && <p className="report-summary">{day.summary}</p>}
          {day.highlights.some((h) => h.history_context) && (
            <div className="report-section-block">
              <h4>{t('reports.history_context')}</h4>
              <ul className="report-list">
                {day.highlights
                  .filter((h) => h.history_context)
                  .map((h, idx) => (
                    <li key={`history-${h.source_refs.join(',')}-${idx}`}>
                      <span>{h.history_context}</span>
                      {h.referenced_report_dates && h.referenced_report_dates.length > 0 && (
                        <span className="muted small">
                          {t('reports.referenced_dates', {
                            dates: h.referenced_report_dates.join(t('common_ui.list_sep')),
                          })}
                        </span>
                      )}
                    </li>
                  ))}
              </ul>
            </div>
          )}
          <div className="report-section-block">
            <h4>{t('reports.progress')}</h4>
            <ul className="report-list">
              {day.highlights.map((h, idx) => (
                <li key={`${h.source_refs.join(',')}-${idx}`}>
                  <span className="report-meta">{[...h.author_names, h.time].filter(Boolean).join(' · ')}</span>
                  {t('reports.colon')}
                  <span>{h.text}</span>
                  {h.kind === 'linked_thread' && h.evidence_reason && (
                    <div className="muted small">{t('reports.evidence', { reason: h.evidence_reason })}</div>
                  )}
                </li>
              ))}
            </ul>
          </div>
          <details className="report-details">
            <summary>{t('reports.details')}</summary>
            <ul className="report-list">
              {day.sections.records.map((r) => (
                <li key={r.ref}>
                  <span className="report-meta">{[r.author_name, r.time].filter(Boolean).join(' · ')}</span>
                  {t('reports.colon')}
                  <span>{r.text}</span>
                </li>
              ))}
            </ul>
            {day.sections.members.length > 0 && (
              <p className="muted small">
                {day.sections.members
                  .map((m) => plural('reports.member_records', m.records, { name: m.author_name }))
                  .join(' · ')}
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
            {refreshing ? t('common_ui.refreshing') : t('reports.refresh')}
          </button>
        )}
      </div>
      {group.days.length === 0 && <p className="muted small">{t('reports.empty_range')}</p>}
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
    <section data-testid="section-reports">
      <div className="section-head">
        <h2>{t('reports.title')}</h2>
        <div className="row-actions">
          <button type="button" className="btn-secondary small" onClick={() => setShowMarkdown((v) => !v)}>
            {showMarkdown ? t('reports.view_preview') : t('reports.view_markdown')}
          </button>
        </div>
      </div>

      <div className="card">
        <div className="filter-bar">
          <label className="inline-label small muted">
            {t('common_ui.start_date')}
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
            {t('common_ui.end_date')}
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
            <option value="">{t('reports.filter.all_enabled')}</option>
            {selectableProjects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.key})
              </option>
            ))}
          </select>
          <select value={member} onChange={(e) => setMember(e.target.value)}>
            <option value="">{t('common_ui.all_members')}</option>
            <option value="me">{t('reports.filter.only_me')}</option>
            {members.map((m) => (
              <option key={m.id} value={m.id}>
                {m.display_name || m.email}
              </option>
            ))}
          </select>
        </div>
        {report && (
          <p className="muted small mt">
            {report.start_date === report.end_date
              ? t('reports.date_single', { date: report.start_date, timezone: report.timezone })
              : t('reports.date_range', { start: report.start_date, end: report.end_date, timezone: report.timezone })}
          </p>
        )}
        {error && <div className="alert-error mt">{error}</div>}
      </div>

      {loading && !report && !overview ? (
        <p className="muted mt">{t('common_ui.loading')}</p>
      ) : selectableProjects.length === 0 ? (
        <p className="muted mt">{t('reports.no_enabled_projects')}</p>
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
