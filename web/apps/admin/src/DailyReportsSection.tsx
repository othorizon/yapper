import { useEffect, useState } from 'react';
import { api, type DailyReportData, type ProjectRow, type ReportEntry, type TeamMember } from './api';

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
  empty: '暂无记录',
};

function SectionBlock({ title, entries }: { title: string; entries: ReportEntry[] }) {
  if (!entries || entries.length === 0) return null;
  return (
    <div className="report-section-block">
      <h4>{title}</h4>
      <ul className="report-list">
        {entries.map((e, idx) => (
          <li key={`${e.source_ref || idx}-${idx}`}>
            <span className="report-meta">
              {[e.author_name, e.project_name, e.timestamp].filter(Boolean).join(' · ')}
            </span>
            {e.author_name || e.project_name || e.timestamp ? '：' : ''}
            <span>{e.text}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

export function DailyReportsSection({
  projects,
  members,
}: {
  projects: ProjectRow[];
  members: TeamMember[];
}) {
  const [startDate, setStartDate] = useState(todayLocalISO);
  const [endDate, setEndDate] = useState(todayLocalISO);
  const [projectId, setProjectId] = useState('');
  const [member, setMember] = useState('');
  const [report, setReport] = useState<DailyReportData | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState('');
  const [showMarkdown, setShowMarkdown] = useState(false);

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

  async function handleRefresh() {
    setRefreshing(true);
    setError('');
    try {
      const res = await api.refreshDailyReport({
        date: endDate,
        project_id: projectId || undefined,
        member: member || undefined,
      });
      if (startDate === endDate) {
        setReport(res.report);
      } else {
        await loadReport();
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshing(false);
    }
  }

  const hasAny =
    report &&
    report.sections.completed.length +
      report.sections.in_progress.length +
      report.sections.decisions.length +
      report.sections.risks.length +
      report.sections.activity.length >
      0;

  return (
    <section>
      <div className="section-head">
        <h2>团队日报</h2>
        <div className="row-actions">
          <button
            type="button"
            className="btn-secondary small"
            onClick={() => setShowMarkdown((v) => !v)}
          >
            {showMarkdown ? '结构视图' : 'Markdown 原文'}
          </button>
          <button
            type="button"
            className="btn-primary small"
            disabled={refreshing || loading}
            onClick={() => void handleRefresh()}
          >
            {refreshing ? '刷新中…' : '刷新日报'}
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
            <option value="">全部可见项目与动态</option>
            {projects.map((p) => (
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

        {error && <div className="alert-error mt">{error}</div>}

        {loading && !report ? (
          <p className="muted mt">加载中…</p>
        ) : report ? (
          <div className="mt">
            <div className="report-status-line">
              <span className="badge">{STATUS_TEXT[report.status] || report.status}</span>
              <span className="muted small">
                范围：{report.start_date === report.end_date ? report.start_date : `${report.start_date} 至 ${report.end_date}`}（{report.timezone}）
              </span>
            </div>

            {showMarkdown ? (
              <pre className="code-block mt">{report.content_md}</pre>
            ) : !hasAny ? (
              <p className="muted mt">所选范围内暂无已纳入团队动态的工作记录。</p>
            ) : (
              <div className="mt">
                <SectionBlock title="核心完成与交付" entries={report.sections.completed} />
                <SectionBlock title="推进中工作" entries={report.sections.in_progress} />
                <SectionBlock title="关键技术决策与讨论" entries={report.sections.decisions} />
                <SectionBlock title="风险与阻塞项" entries={report.sections.risks} />
                <SectionBlock title="工作动态明细" entries={report.sections.activity} />
              </div>
            )}
          </div>
        ) : null}
      </div>
    </section>
  );
}
