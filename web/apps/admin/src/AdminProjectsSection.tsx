import { useEffect, useState } from 'react';
import {
  api,
  type DailyReportData,
  type ProjectNoteRow,
  type ProjectOverviewData,
  type ProjectOverviewRow,
  type ProjectReports,
  type ProjectRow,
  type TeamMember,
} from './api';
import { ProjectGroup, ProjectOverviewCard, todayLocalISO } from './DailyReportsSection';
import { formatDateTime, i18n, t } from './i18n';
import { visibilityLabel } from './ProjectVisibility';

function AdminProjectNotesCard({ project }: { project: ProjectRow }) {
  const [notes, setNotes] = useState<ProjectNoteRow[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError('');
    setNotes([]);
    void api
      .adminListProjectNotes(project.id)
      .then((res) => {
        if (active) setNotes(res.notes ?? []);
      })
      .catch((err) => {
        if (active) setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [project.id]);

  return (
    <div className="card mt">
      <div className="section-head">
        <h3>{t('admin_projects.notes_title', { name: project.name })}</h3>
        <span className="badge">{visibilityLabel(project.visibility)}</span>
      </div>
      {error && <div className="alert-error">{error}</div>}
      {loading ? (
        <p className="muted small">{t('common_ui.loading')}</p>
      ) : notes.length === 0 ? (
        <p className="muted small">{t('notes.empty')}</p>
      ) : (
        <ul className="note-list">
          {notes.map((note) => {
            const meta = [note.author_name, formatDateTime(note.created_at)].filter(Boolean).join(' · ');
            return (
              <li key={note.id} className="note-row">
                <div className="note-body">
                  {note.title && <div className="note-title">{note.title}</div>}
                  <div className="note-content">{note.content}</div>
                  {meta && <div className="muted small note-meta">{meta}</div>}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

/**
 * Admin-console view across every project regardless of visibility:
 * all projects, project overviews, project daily reports, project notes,
 * and manual refresh (single project or all enabled projects).
 */
export function AdminProjectsSection({
  members,
  onNotice,
}: {
  members: TeamMember[];
  onNotice?: (msg: string) => void;
}) {
  const [projects, setProjects] = useState<ProjectRow[]>([]);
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

  const selectedProject = projectId ? projects.find((p) => p.id === projectId) : undefined;
  const reportEnabled = projects.filter((p) => p.daily_report_enabled);
  const overviewEnabled = projects.filter((p) => p.overview_enabled);
  const shownReports = reportEnabled.filter((p) => !projectId || p.id === projectId);
  const shownOverviews = overviewEnabled.filter((p) => !projectId || p.id === projectId);

  async function loadAll(nextProjectId = projectId) {
    setLoading(true);
    setError('');
    try {
      const projRes = await api.adminListProjects();
      const allProjects = projRes.projects ?? [];
      setProjects(allProjects);

      const liveId = nextProjectId && allProjects.some((p) => p.id === nextProjectId) ? nextProjectId : '';
      if (liveId !== nextProjectId) {
        setProjectId(liveId);
      }
      const selected = liveId ? allProjects.find((p) => p.id === liveId) : undefined;
      const shouldFetchReport = !selected || selected.daily_report_enabled;
      const shouldFetchOverview = !selected || selected.overview_enabled;

      const [repRes, ovRes] = await Promise.all([
        shouldFetchReport
          ? api.adminGetDailyReport({
              start_date: startDate,
              end_date: endDate,
              project_id: liveId || undefined,
              member: member || undefined,
            })
          : Promise.resolve(null),
        shouldFetchOverview
          ? api.adminGetProjectOverview({
              project_id: liveId || undefined,
            })
          : Promise.resolve(null),
      ]);
      setReport(repRes ? repRes.report : null);
      setOverview(ovRes ? ovRes.overview : null);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadAll();
  }, [startDate, endDate, projectId, member]);

  async function handleRefreshReport(targetId?: string) {
    setRefreshingReportId(targetId || '__all__');
    setError('');
    try {
      await api.adminRefreshDailyReport({
        date: endDate,
        project_id: targetId || undefined,
      });
      await loadAll();
      if (!targetId) onNotice?.(t('admin_projects.refreshed_reports'));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshingReportId('');
    }
  }

  async function handleRefreshOverview(targetId?: string) {
    setRefreshingOverviewId(targetId || '__all__');
    setError('');
    try {
      await api.adminRefreshProjectOverview({
        project_id: targetId || undefined,
      });
      await loadAll();
      if (!targetId) onNotice?.(t('admin_projects.refreshed_overviews'));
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
        permission: 'admin',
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
        permission: 'admin',
        days: [],
      },
  );

  return (
    <section data-testid="section-admin-projects">
      <div className="section-head">
        <h2>{t('common_ui.all_projects')}</h2>
        <div className="row-actions">
          <button
            type="button"
            className="btn-secondary small"
            disabled={refreshingOverviewId !== '' || overviewEnabled.length === 0}
            onClick={() => void handleRefreshOverview()}
          >
            {refreshingOverviewId === '__all__' ? t('common_ui.refreshing') : t('admin_projects.refresh_all_overviews')}
          </button>
          <button
            type="button"
            className="btn-secondary small"
            disabled={refreshingReportId !== '' || reportEnabled.length === 0}
            onClick={() => void handleRefreshReport()}
          >
            {refreshingReportId === '__all__' ? t('common_ui.refreshing') : t('admin_projects.refresh_all_reports')}
          </button>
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
            <option value="">{t('common_ui.all_projects')}</option>
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.key}) · {visibilityLabel(p.visibility)}
              </option>
            ))}
          </select>
          <select value={member} onChange={(e) => setMember(e.target.value)}>
            <option value="">{t('common_ui.all_members')}</option>
            {members.map((m) => (
              <option key={m.id} value={m.id}>
                {m.display_name || m.email}
              </option>
            ))}
          </select>
        </div>
        {error && <div className="alert-error mt">{error}</div>}
      </div>

      <div className="card mt">
        <div className="section-head">
          <h3>{t('admin_projects.list_title')}</h3>
          {selectedProject && (
            <button type="button" className="btn-ghost small" onClick={() => setProjectId('')}>
              {t('admin_projects.show_all')}
            </button>
          )}
        </div>
        {loading && projects.length === 0 ? (
          <p className="muted small">{t('common_ui.loading')}</p>
        ) : projects.length === 0 ? (
          <p className="muted small">{t('admin_projects.empty')}</p>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>{t('admin_projects.col.project')}</th>
                <th>{t('admin_projects.col.owner')}</th>
                <th>{t('admin_projects.col.visibility')}</th>
                <th>{t('admin_projects.col.reports')}</th>
                <th>{t('admin_projects.col.items')}</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {projects.map((p) => {
                const isSelected = projectId === p.id;
                return (
                  <tr key={p.id} className={isSelected ? 'clickable-row selected' : 'clickable-row'} onClick={() => setProjectId(isSelected ? '' : p.id)}>
                    <td>
                      <strong>{p.key}</strong> {p.name}
                    </td>
                    <td>{p.owner_name || '—'}</td>
                    <td>
                      <span className="badge">{visibilityLabel(p.visibility)}</span>
                    </td>
                    <td>
                      {p.daily_report_enabled && <span className="badge">{t('admin_projects.badge.report')}</span>}
                      {p.overview_enabled && <span className="badge">{t('admin_projects.badge.overview')}</span>}
                      {!p.daily_report_enabled && !p.overview_enabled && <span className="muted small">{t('admin_projects.badge.off')}</span>}
                    </td>
                    <td>{i18n().formatNumber(p.open_items)}</td>
                    <td>
                      <button
                        type="button"
                        className="btn-secondary small"
                        onClick={(e) => {
                          e.stopPropagation();
                          setProjectId(isSelected ? '' : p.id);
                        }}
                      >
                        {isSelected ? t('common_ui.collapse') : t('admin_projects.view')}
                      </button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>

      {selectedProject && <AdminProjectNotesCard project={selectedProject} />}

      {overviewItems.map((item) => (
        <ProjectOverviewCard
          key={`admin-overview-${item.project_id}`}
          item={item}
          canRefresh
          refreshing={refreshingOverviewId === item.project_id}
          busy={refreshingOverviewId !== ''}
          onRefresh={(id) => void handleRefreshOverview(id)}
        />
      ))}

      {reportGroups.map((g) => (
        <ProjectGroup
          key={`admin-report-${g.project_id}`}
          group={g}
          showMarkdown={showMarkdown}
          canRefresh
          refreshing={refreshingReportId === g.project_id}
          busy={refreshingReportId !== ''}
          onRefresh={(id) => void handleRefreshReport(id)}
        />
      ))}

      {!loading && projects.length > 0 && overviewItems.length === 0 && reportGroups.length === 0 && (
        <p className="muted mt">
          {selectedProject ? t('admin_projects.none_enabled_selected') : t('admin_projects.none_enabled_all')}
        </p>
      )}
    </section>
  );
}
