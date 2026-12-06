import { useEffect, useState } from 'react';
import { api, type DailyReportData, type DayReport, type ProjectReports, type ProjectRow, type TeamMember } from './api';

function todayLocalISO(): string {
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

function ProjectGroup({
  group,
  showMarkdown,
  refreshing,
  busy,
  onRefresh,
}: {
  group: ProjectReports;
  showMarkdown: boolean;
  refreshing: boolean;
  busy: boolean;
  onRefresh: (projectId: string) => void;
}) {
  return (
    <div className="card report-project">
      <div className="section-head">
        <h3>{group.project_name}</h3>
        {group.permission === 'owner' && (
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
 * Project daily reports a member can read, grouped by project. Reading never generates a
 * report; only a project's owner sees “刷新日报”.
 */
export function DailyReportsSection({ projects, members }: { projects: ProjectRow[]; members: TeamMember[] }) {
  const [startDate, setStartDate] = useState(todayLocalISO);
  const [endDate, setEndDate] = useState(todayLocalISO);
  const [projectId, setProjectId] = useState('');
  const [member, setMember] = useState('');
  const [report, setReport] = useState<DailyReportData | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshingId, setRefreshingId] = useState('');
  const [error, setError] = useState('');
  const [showMarkdown, setShowMarkdown] = useState(false);

  const enabled = projects.filter((p) => p.daily_report_enabled);
  // Projects without a report in the range still get a group, so their owner can refresh them.
  const shown = enabled.filter((p) => !projectId || p.id === projectId);

  async function loadReport() {
    setLoading(true);
    setError('');
    try {
      const res = await api.getDailyReport({
        start_date: startDate,
        end_date: endDate,
        project_id: projectId || undefined,
        member: member || undefined,
      });
      setReport(res.report);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadReport();
  }, [startDate, endDate, projectId, member]);

  async function handleRefresh(id: string) {
    setRefreshingId(id);
    setError('');
    try {
      await api.refreshDailyReport({ date: endDate, project_id: id });
      await loadReport();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshingId('');
    }
  }

  const groups: ProjectReports[] = shown.map(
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
        <h2>项目日报</h2>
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
            {enabled.map((p) => (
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

      {loading && !report ? (
        <p className="muted mt">正在加载…</p>
      ) : enabled.length === 0 ? (
        <p className="muted mt">还没有开启项目日报的项目。项目 owner 可以在项目设置里打开。</p>
      ) : (
        groups.map((g) => (
          <ProjectGroup
            key={g.project_id}
            group={g}
            showMarkdown={showMarkdown}
            refreshing={refreshingId === g.project_id}
            busy={refreshingId !== ''}
            onRefresh={(id) => void handleRefresh(id)}
          />
        ))
      )}
    </section>
  );
}
