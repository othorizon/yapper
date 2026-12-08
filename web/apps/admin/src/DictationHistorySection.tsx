import { Fragment, useEffect, useMemo, useState } from 'react';
import { api, ApiError, type HistoryFilter, type ProjectRow, type VoiceAssetRow } from './api';
import { PaginationBar } from './AdminAssetsSection';
import {
  batchSelection,
  type AllMatching,
  displayText,
  failedCount,
  historyFilter,
  MAX_FILTERED_BATCH,
  moveTargets,
  othersWillSee,
  toggleRows,
} from './dictationHistory';
import { formatDateTime, plural, t } from './i18n';

/** The type filter's values, in order; '' shows every type. */
type SourceTypeFilter = 'dictation' | 'voice_memo' | 'recording' | '';
const SOURCE_TYPES: readonly SourceTypeFilter[] = ['dictation', 'voice_memo', 'recording', ''];
const KINDS = ['dictation', 'voice_memo', 'recording'] as const;
const isKind = (v: string): v is (typeof KINDS)[number] => (KINDS as readonly string[]).includes(v);

const sourceLabel = (v: SourceTypeFilter) => t(`history.filter.type.${v || 'all'}`);
/** Where moving into this project puts the work content: its daily report, its overview, or both. */
const moveBody = (p: ProjectRow) =>
  t(`history.move_confirm.body.${p.daily_report_enabled && p.overview_enabled ? 'both' : p.daily_report_enabled ? 'report' : 'overview'}`);
const kindLabel = (v: string) => (isKind(v) ? t(`history.kind.${v}`) : v);

const UNASSIGNED = 'unassigned';

/** A batch action waiting for the person to confirm it. */
type Pending = { kind: 'delete' } | { kind: 'move'; project: ProjectRow };

/**
 * The member's own dictations: filter by type, project, words and dates; select rows, a page or everything that
 * matches; move the selection to a project (or Unassigned) or delete it.
 */
export function DictationHistorySection({ onNotice }: { onNotice: (msg: string) => void }) {
  const [projects, setProjects] = useState<ProjectRow[]>([]);
  const [sourceType, setSourceType] = useState<SourceTypeFilter>('dictation');
  const [projectId, setProjectId] = useState('');
  const [queryInput, setQueryInput] = useState('');
  const [query, setQuery] = useState('');
  const [fromDate, setFromDate] = useState('');
  const [toDate, setToDate] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [reload, setReload] = useState(0);

  const [rows, setRows] = useState<VoiceAssetRow[]>([]);
  const [total, setTotal] = useState(0);
  // The filter and server time of the rows on screen; "select all" freezes them into allMatching.
  const [listed, setListed] = useState<{ filter: HistoryFilter; at: string } | null>(null);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState('');
  const [expanded, setExpanded] = useState<string | null>(null);
  const [audio, setAudio] = useState<{ takeId: string; url: string } | null>(null);

  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [allMatching, setAllMatching] = useState<AllMatching | null>(null);
  const [anchor, setAnchor] = useState<number | null>(null);
  const [pending, setPending] = useState<Pending | null>(null);
  const [busy, setBusy] = useState(false);

  const filter = useMemo(
    () => historyFilter({ sourceType, projectId, query, fromDate, toDate }),
    [sourceType, projectId, query, fromDate, toDate],
  );
  const targets = useMemo(() => moveTargets(projects), [projects]);

  useEffect(() => {
    void api.listProjects().then((r) => setProjects(r.projects)).catch(() => setProjects([]));
  }, []);

  useEffect(() => {
    const t = setTimeout(() => setQuery(queryInput.trim()), 300);
    return () => clearTimeout(t);
  }, [queryInput]);

  // A new filter starts from the first page with nothing selected.
  useEffect(() => {
    setPage(1);
    clearSelection();
  }, [filter]);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setErr('');
    const requested = filter;
    void api
      .myVoiceAssets({ ...requested, page, page_size: pageSize })
      .then((res) => {
        if (cancelled) return;
        // Deleting or moving away the last page's rows leaves this page past the end: show the new last page.
        const lastPage = Math.max(1, Math.ceil(res.total / pageSize));
        if (res.assets.length === 0 && page > lastPage) {
          setPage(lastPage);
          return;
        }
        setRows(res.assets);
        setTotal(res.total);
        setListed({ filter: requested, at: res.server_time });
      })
      .catch((e) => {
        if (!cancelled) setErr(e instanceof Error ? e.message : String(e));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [filter, page, pageSize, reload]);

  function clearSelection() {
    setSelected(new Set());
    setAllMatching(null);
    setAnchor(null);
  }

  // Until the rows for the current filter arrive, the rows on screen belong to the previous one: no selecting.
  const current = !loading && listed?.filter === filter;
  const pageIds = current ? rows.map((r) => r.take_id) : [];
  const pageAllSelected = pageIds.length > 0 && pageIds.every((id) => Boolean(allMatching) || selected.has(id));
  const count = allMatching ? allMatching.total : selected.size;

  function toggleRow(index: number, shift: boolean) {
    // Unchecking a row while everything matching is selected leaves the rest of this page selected.
    if (!current) return;
    const base = allMatching ? new Set(pageIds) : selected;
    setAllMatching(null);
    setSelected(toggleRows(base, pageIds, index, anchor, shift));
    setAnchor(index);
  }

  function togglePage() {
    if (pageAllSelected) {
      clearSelection();
    } else {
      setAllMatching(null);
      setSelected(new Set([...selected, ...pageIds]));
    }
  }

  function chooseMoveTarget(value: string) {
    if (!value) return;
    if (value === UNASSIGNED) {
      void runMove(null);
      return;
    }
    const project = targets.find((p) => p.id === value);
    if (!project) return;
    if (othersWillSee(project)) setPending({ kind: 'move', project });
    else void runMove(project);
  }

  function batchError(e: unknown, action: 'move' | 'delete'): string {
    if (e instanceof ApiError && e.code === 'too_many') return t('history.error.over_limit', { limit: MAX_FILTERED_BATCH, things });
    if (e instanceof ApiError && e.status === 403) return t('history.error.not_writable');
    const failed = failedCount(e);
    if (failed !== null) return t(`history.error.${action}_failed`, { count: countOf(failed) });
    return e instanceof Error ? e.message : String(e);
  }

  async function runMove(project: ProjectRow | null) {
    setPending(null);
    setBusy(true);
    setErr('');
    try {
      await api.moveVoiceAssets(batchSelection(allMatching, selected), project?.id ?? null);
      // Every chosen dictation is in the project now, including any already there (which moved_count leaves out).
      onNotice(t('history.moved', { count: countOf(count), project: project ? project.name : t('project.inbox') }));
      clearSelection();
    } catch (e) {
      setErr(batchError(e, 'move'));
    } finally {
      setBusy(false);
      setAnchor(null);
      setReload((n) => n + 1);
    }
  }

  async function runDelete() {
    setPending(null);
    setBusy(true);
    setErr('');
    try {
      const res = await api.deleteVoiceAssets(batchSelection(allMatching, selected));
      onNotice(t('history.deleted', { count: countOf(res.deleted_count) }));
      clearSelection();
    } catch (e) {
      setErr(batchError(e, 'delete'));
    } finally {
      setBusy(false);
      setAnchor(null);
      setReload((n) => n + 1);
    }
  }

  async function playAudio(takeId: string) {
    setErr('');
    try {
      const res = await api.myVoiceAssetAudioURL(takeId);
      setAudio({ takeId, url: res.download_url });
    } catch (e) {
      setErr(e instanceof ApiError && e.status === 404 ? t('history.no_audio') : e instanceof Error ? e.message : String(e));
    }
  }

  const filtered = Boolean(projectId || query || fromDate || toDate);
  // Messages name what is listed: dictations, voice notes, recordings, or entries of every type.
  const kind = sourceType || 'all';
  const things = t(`history.things.${kind}`);
  const countOf = (n: number) => plural(`history.count.${kind}`, n);

  return (
    <section>
      <h2>{t('history.title')}</h2>
      <div className="card">
        <div className="filter-bar">
          <select aria-label={t('history.filter.type')} value={sourceType} onChange={(e) => setSourceType(e.target.value as SourceTypeFilter)}>
            {SOURCE_TYPES.map((value) => (
              <option key={value} value={value}>
                {sourceLabel(value)}
              </option>
            ))}
          </select>
          <select aria-label={t('history.filter.project')} value={projectId} onChange={(e) => setProjectId(e.target.value)}>
            <option value="">{t('history.filter.project.all')}</option>
            <option value={UNASSIGNED}>{t('project.inbox')}</option>
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
          <input
            type="search"
            placeholder={t('history.search', { things })}
            value={queryInput}
            onChange={(e) => setQueryInput(e.target.value)}
          />
          <span className="inline-label">
            <input
              type="date"
              aria-label={t('history.filter.from')}
              value={fromDate}
              max={toDate || undefined}
              onChange={(e) => setFromDate(e.target.value)}
            />
            <span className="muted">{t('history.filter.range_to')}</span>
            <input
              type="date"
              aria-label={t('history.filter.to')}
              value={toDate}
              min={fromDate || undefined}
              onChange={(e) => setToDate(e.target.value)}
            />
          </span>
        </div>

        {count > 0 && (
          <div className="selection-bar">
            <span>{t('history.selected', { n: count })}</span>
            <select
              aria-label={t('history.move')}
              value=""
              disabled={busy}
              onChange={(e) => chooseMoveTarget(e.target.value)}
            >
              <option value="" disabled>
                {t('history.move')}
              </option>
              <option value={UNASSIGNED}>{t('project.inbox')}</option>
              {targets.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
            <button type="button" className="btn-danger small" disabled={busy} onClick={() => setPending({ kind: 'delete' })}>
              {t('history.delete')}
            </button>
            <button type="button" className="btn-ghost small" disabled={busy} onClick={clearSelection}>
              {t('history.deselect')}
            </button>
          </div>
        )}

        {pageAllSelected && total > pageIds.length && (
          <div className="selection-hint small">
            {allMatching ? (
              <span>{t('history.all_selected', { n: allMatching.total, count: countOf(allMatching.total) })}</span>
            ) : total <= MAX_FILTERED_BATCH ? (
              <>
                <span>{plural('history.page_selected', pageIds.length, { count: countOf(pageIds.length) })}</span>
                <button
                  type="button"
                  className="link-button"
                  onClick={() => listed && setAllMatching({ filter: listed.filter, listedAt: listed.at, total })}
                >
                  {t('history.select_all', { n: total })}
                </button>
              </>
            ) : (
              <span className="muted">
                {plural('history.page_selected', pageIds.length, { count: countOf(pageIds.length) })} {t('history.limit_hint', { total, limit: MAX_FILTERED_BATCH })}
              </span>
            )}
          </div>
        )}

        {err && <div className="alert-error">{err}</div>}
        <table className="table">
          <thead>
            <tr>
              <th className="check-cell">
                <input
                  type="checkbox"
                  aria-label={t('history.select_page')}
                  checked={pageAllSelected}
                  disabled={pageIds.length === 0}
                  onChange={togglePage}
                />
              </th>
              <th>{t('history.col.time')}</th>
              <th>{t('history.col.text')}</th>
              <th>{t('history.col.app')}</th>
              <th>{t('history.col.project')}</th>
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 && (
              <tr>
                <td colSpan={5} className="muted">
                  {loading ? t('history.loading') : filtered ? t('history.no_match', { things }) : t('history.empty', { things })}
                </td>
              </tr>
            )}
            {rows.map((v, i) => {
              const isOpen = expanded === v.take_id;
              const checked = Boolean(allMatching) || selected.has(v.take_id);
              return (
                <Fragment key={v.take_id}>
                  <tr
                    className={checked ? 'clickable-row selected' : 'clickable-row'}
                    onClick={() => setExpanded(isOpen ? null : v.take_id)}
                  >
                    <td className="check-cell" onClick={(e) => e.stopPropagation()}>
                      <input
                        type="checkbox"
                        aria-label={t('history.select_row')}
                        checked={checked}
                        disabled={!current}
                        onChange={() => {}}
                        onClick={(e) => toggleRow(i, e.shiftKey)}
                      />
                    </td>
                    <td className="nowrap">{formatDateTime(v.timestamp)}</td>
                    <td>
                      <div className="clamp-2">{displayText(v) || '—'}</div>
                    </td>
                    <td>
                      <div>{v.app_name || '—'}</div>
                      {!sourceType && <div className="muted small">{kindLabel(v.source_type)}</div>}
                    </td>
                    <td>
                      <div>{v.project_name || t('project.inbox')}</div>
                      {v.project_memory_status === 'filtered_non_work' && (
                        <span className="badge">{t('history.not_in_report')}</span>
                      )}
                    </td>
                  </tr>
                  {isOpen && (
                    <tr className="detail-row">
                      <td />
                      <td colSpan={4}>
                        <div className="detail-text">{displayText(v) || '—'}</div>
                        {v.raw_text && v.raw_text !== displayText(v) && (
                          <div className="mt">
                            <div className="muted small">{t('history.raw_text')}</div>
                            <div className="detail-text">{v.raw_text}</div>
                          </div>
                        )}
                        {(v.audio_path || v.audio_file_id) && (
                          <div className="mt">
                            {audio?.takeId === v.take_id ? (
                              <audio controls autoPlay src={audio.url} />
                            ) : (
                              <button type="button" className="btn-secondary small" onClick={() => void playAudio(v.take_id)}>
                                {t('history.play')}
                              </button>
                            )}
                          </div>
                        )}
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
        <PaginationBar
          page={page}
          pageSize={pageSize}
          total={total}
          loading={loading}
          onPageChange={(n) => {
            // Rows on another page stay selected; everything matching does not change with the page.
            setPage(n);
            setAnchor(null);
          }}
          onPageSizeChange={(n) => {
            setPageSize(n);
            setPage(1);
            setAnchor(null);
          }}
        />
      </div>

      {pending && (
        <div className="modal-backdrop" onClick={() => setPending(null)}>
          <div className="modal" role="dialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
            {pending.kind === 'delete' ? (
              <>
                <h3>{t('history.delete_confirm.title', { count: countOf(count) })}</h3>
                <p className="muted">{t('history.delete_confirm.body')}</p>
              </>
            ) : (
              <>
                <h3>{t('history.move_confirm.title', { count: countOf(count), project: pending.project.name })}</h3>
                <p className="muted">{moveBody(pending.project)}</p>
              </>
            )}
            <div className="modal-actions">
              <button type="button" className="btn-secondary" onClick={() => setPending(null)}>
                {t('history.cancel')}
              </button>
              {pending.kind === 'delete' ? (
                <button type="button" className="btn-danger" onClick={() => void runDelete()}>
                  {t('history.delete')}
                </button>
              ) : (
                <button type="button" className="btn-primary" onClick={() => void runMove(pending.project)}>
                  {t('history.move_confirm.ok')}
                </button>
              )}
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
