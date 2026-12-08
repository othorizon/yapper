import { Fragment, useEffect, useState } from 'react';
import { api, type ProjectRow, type TeamMember, type UsageLedgerRow, type VoiceAssetRow } from './api';
import { formatDateTime, i18n, plural, t } from './i18n';

const PAGE_SIZES = [20, 50, 100];

const PROJECT_STATUS_KEYS = ['pending', 'processing', 'included', 'filtered_non_work', 'failed'] as const;
const SOURCE_KEYS = ['dictation', 'voice_memo', 'recording'] as const;
const JOB_KEYS = ['asr', 'polish', 'translate', 'vision', 'organize', 'memory', 'vocab', 'report'] as const;

const isOneOf = <T extends string>(list: readonly T[], v: string): v is T => (list as readonly string[]).includes(v);

const projectStatusLabel = (v: string) =>
  v === 'unassigned'
    ? t('project.inbox')
    : isOneOf(PROJECT_STATUS_KEYS, v)
      ? t(`assets.status.${v}`)
      : v || '—';

const sourceLabel = (v: string) => (isOneOf(SOURCE_KEYS, v) ? t(`assets.source.${v}`) : v);

const jobLabel = (v: string) => (isOneOf(JOB_KEYS, v) ? t(`ledger.job.${v}`) : v);

export function PaginationBar({
  page,
  pageSize,
  total,
  loading,
  onPageChange,
  onPageSizeChange,
}: {
  page: number;
  pageSize: number;
  total: number;
  loading: boolean;
  onPageChange: (next: number) => void;
  onPageSizeChange: (nextSize: number) => void;
}) {
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  return (
    <div className="pagination-bar">
      <span className="muted small">
        {plural('pagination.summary', total, { page, totalPages })}
      </span>
      <div className="pagination-controls">
        <label className="small muted inline-label">
          {t('pagination.per_page')}
          <select
            value={pageSize}
            disabled={loading}
            onChange={(e) => onPageSizeChange(Number(e.target.value))}
          >
            {PAGE_SIZES.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </label>
        <button
          type="button"
          className="btn-secondary small"
          disabled={loading || page <= 1}
          onClick={() => onPageChange(page - 1)}
        >
          {t('pagination.prev')}
        </button>
        <button
          type="button"
          className="btn-secondary small"
          disabled={loading || page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          {t('pagination.next')}
        </button>
      </div>
    </div>
  );
}

export function AdminAssetsSection({
  members,
  projects = [],
}: {
  members: TeamMember[];
  projects?: ProjectRow[];
}) {
  // Independent state for Voice Assets table
  const [assets, setAssets] = useState<VoiceAssetRow[]>([]);
  const [assetsTotal, setAssetsTotal] = useState(0);
  const [assetsPage, setAssetsPage] = useState(1);
  const [assetsPageSize, setAssetsPageSize] = useState(20);
  const [assetsLoading, setAssetsLoading] = useState(false);
  const [assetsErr, setAssetsErr] = useState('');
  const [assetUserId, setAssetUserId] = useState('');
  const [assetProjectId, setAssetProjectId] = useState('');
  const [assetSource, setAssetSource] = useState('');
  const [assetProjectStatus, setAssetProjectStatus] = useState('');
  const [assetQueryInput, setAssetQueryInput] = useState('');
  const [assetQuery, setAssetQuery] = useState('');
  const [expandedAssetId, setExpandedAssetId] = useState<string | null>(null);
  const [downloadingTakeId, setDownloadingTakeId] = useState('');

  // Independent state for Usage Ledger table
  const [ledger, setLedger] = useState<UsageLedgerRow[]>([]);
  const [ledgerTotal, setLedgerTotal] = useState(0);
  const [ledgerPage, setLedgerPage] = useState(1);
  const [ledgerPageSize, setLedgerPageSize] = useState(20);
  const [ledgerLoading, setLedgerLoading] = useState(false);
  const [ledgerErr, setLedgerErr] = useState('');
  const [ledgerUserId, setLedgerUserId] = useState('');
  const [ledgerJobType, setLedgerJobType] = useState('');
  const [ledgerModelInput, setLedgerModelInput] = useState('');
  const [ledgerModel, setLedgerModel] = useState('');

  // 300ms debounce for text filters
  useEffect(() => {
    const t = setTimeout(() => {
      setAssetQuery(assetQueryInput.trim());
      setAssetsPage(1);
    }, 300);
    return () => clearTimeout(t);
  }, [assetQueryInput]);

  useEffect(() => {
    const t = setTimeout(() => {
      setLedgerModel(ledgerModelInput.trim());
      setLedgerPage(1);
    }, 300);
    return () => clearTimeout(t);
  }, [ledgerModelInput]);

  // Fetch Voice Assets independently
  useEffect(() => {
    let cancelled = false;
    setAssetsLoading(true);
    setAssetsErr('');
    void api
      .adminVoiceAssets({
        page: assetsPage,
        page_size: assetsPageSize,
        user_id: assetUserId || undefined,
        project_id: assetProjectId || undefined,
        source_type: assetSource || undefined,
        project_memory_status: assetProjectStatus || undefined,
        q: assetQuery || undefined,
      })
      .then((res) => {
        if (cancelled) return;
        setAssets(res.assets);
        setAssetsTotal(res.total);
      })
      .catch((e) => {
        if (cancelled) return;
        setAssetsErr(e instanceof Error ? e.message : String(e));
      })
      .finally(() => {
        if (!cancelled) setAssetsLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [assetsPage, assetsPageSize, assetUserId, assetProjectId, assetSource, assetProjectStatus, assetQuery]);

  async function handleDownloadAudio(takeId: string) {
    setDownloadingTakeId(takeId);
    setAssetsErr('');
    try {
      const res = await api.adminVoiceAssetAudioURL(takeId);
      window.open(res.download_url, '_blank', 'noopener,noreferrer');
    } catch (e) {
      setAssetsErr(e instanceof Error ? e.message : String(e));
    } finally {
      setDownloadingTakeId('');
    }
  }

  // Fetch Usage Ledger independently
  useEffect(() => {
    let cancelled = false;
    setLedgerLoading(true);
    setLedgerErr('');
    void api
      .adminUsageLedger({
        page: ledgerPage,
        page_size: ledgerPageSize,
        user_id: ledgerUserId || undefined,
        job_type: ledgerJobType || undefined,
        model: ledgerModel || undefined,
      })
      .then((res) => {
        if (cancelled) return;
        setLedger(res.entries);
        setLedgerTotal(res.total);
      })
      .catch((e) => {
        if (cancelled) return;
        setLedgerErr(e instanceof Error ? e.message : String(e));
      })
      .finally(() => {
        if (!cancelled) setLedgerLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [ledgerPage, ledgerPageSize, ledgerUserId, ledgerJobType, ledgerModel]);

  return (
    <section data-testid="section-admin-assets">
      <h2>{t('assets.title')}</h2>

      <div className="card">
        <div className="table-head-bar">
          <h3>{t('assets.voice_title')}</h3>
          <div className="filter-bar">
            <select
              value={assetUserId}
              onChange={(e) => {
                setAssetUserId(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">{t('common_ui.all_members')}</option>
              {members.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.display_name || m.email}
                </option>
              ))}
            </select>
            <select
              data-testid="assets-project-filter"
              aria-label={t('assets.filter.project_label')}
              value={assetProjectId}
              onChange={(e) => {
                setAssetProjectId(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">{t('common_ui.all_projects')}</option>
              <option value="unassigned">{t('project.inbox')}</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.key})
                </option>
              ))}
            </select>
            <select
              value={assetSource}
              onChange={(e) => {
                setAssetSource(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">{t('assets.filter.all_sources')}</option>
              {SOURCE_KEYS.map((k) => (
                <option key={k} value={k}>
                  {sourceLabel(k)}
                </option>
              ))}
            </select>
            <select
              value={assetProjectStatus}
              onChange={(e) => {
                setAssetProjectStatus(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">{t('assets.filter.all_statuses')}</option>
              <option value="unassigned">{t('project.inbox')}</option>
              <option value="pending">{t('assets.status.pending')}</option>
              <option value="included">{t('assets.status.included')}</option>
              <option value="filtered_non_work">{t('assets.status.filtered_non_work')}</option>
            </select>
            <input
              type="search"
              placeholder={t('assets.filter.search')}
              value={assetQueryInput}
              onChange={(e) => setAssetQueryInput(e.target.value)}
            />
          </div>
        </div>

        {assetsErr && <div className="alert-error">{assetsErr}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>{t('assets.col.time')}</th>
              <th>{t('assets.col.member')}</th>
              <th>{t('assets.col.source_app')}</th>
              <th>{t('assets.col.text')}</th>
              <th>{t('assets.col.project')}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {assets.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {assetsLoading ? t('common_ui.loading') : t('assets.empty')}
                </td>
              </tr>
            )}
            {assets.map((v) => {
              const isOpen = expandedAssetId === v.id;
              const displayText = v.corrected_text || v.polished_text || v.raw_text || '—';
              return (
                <Fragment key={v.id}>
                  <tr
                    className="clickable-row"
                    onClick={() => setExpandedAssetId(isOpen ? null : v.id)}
                  >
                    <td className="nowrap">{formatDateTime(v.timestamp)}</td>
                    <td>{v.user_display_name || v.user_email || '—'}</td>
                    <td>
                      <div>{sourceLabel(v.source_type)}</div>
                      {v.app_name && <div className="muted small">{v.app_name}</div>}
                    </td>
                    <td>
                      <div className="clamp-2">{displayText}</div>
                    </td>
                    <td>
                      <div>{v.project_name || t('project.inbox')}</div>
                      <span className="badge">
                        {projectStatusLabel(v.project_memory_status || '')}
                      </span>
                    </td>
                    <td>
                      <button
                        type="button"
                        className="btn-secondary small"
                        onClick={(e) => {
                          e.stopPropagation();
                          setExpandedAssetId(isOpen ? null : v.id);
                        }}
                      >
                        {isOpen ? t('common_ui.collapse') : t('assets.expand')}
                      </button>
                    </td>
                  </tr>
                  {isOpen && (
                    <tr className="detail-row">
                      <td colSpan={6}>
                        <div className="asset-detail-grid">
                          <div>
                            <div className="muted small">{t('assets.detail.raw_text')}</div>
                            <div className="detail-text">{v.raw_text || '—'}</div>
                          </div>
                          <div>
                            <div className="muted small">{t('assets.detail.final_text')}</div>
                            <div className="detail-text">{v.corrected_text || v.polished_text || '—'}</div>
                          </div>
                          {v.project_summary && (
                            <div>
                              <div className="muted small">{t('assets.detail.report_summary')}</div>
                              <div className="detail-text">{v.project_summary}</div>
                            </div>
                          )}
                          {(v.app_name || v.project_name || v.audio_path || v.audio_file_id) && (
                            <div className="row-actions">
                              <span className="muted small">
                                {[
                                  v.project_name ? t('assets.detail.project', { name: v.project_name }) : t('project.inbox'),
                                  v.app_name ? t('assets.detail.app', { name: v.app_name }) : '',
                                  v.audio_path || v.audio_file_id ? t('assets.detail.has_audio') : '',
                                ]
                                  .filter(Boolean)
                                  .join(' · ')}
                              </span>
                              {(v.audio_path || v.audio_file_id) && (
                                <button
                                  type="button"
                                  className="btn-secondary small"
                                  disabled={downloadingTakeId === v.take_id}
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    void handleDownloadAudio(v.take_id);
                                  }}
                                >
                                  {downloadingTakeId === v.take_id ? t('assets.downloading') : t('assets.download_audio')}
                                </button>
                              )}
                            </div>
                          )}
                        </div>
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
        <PaginationBar
          page={assetsPage}
          pageSize={assetsPageSize}
          total={assetsTotal}
          loading={assetsLoading}
          onPageChange={setAssetsPage}
          onPageSizeChange={(n) => {
            setAssetsPageSize(n);
            setAssetsPage(1);
          }}
        />
      </div>

      <div className="card mt">
        <div className="table-head-bar">
          <h3>{t('ledger.title')}</h3>
          <div className="filter-bar">
            <select
              value={ledgerUserId}
              onChange={(e) => {
                setLedgerUserId(e.target.value);
                setLedgerPage(1);
              }}
            >
              <option value="">{t('ledger.filter.all_users')}</option>
              <option value="system">{t('ledger.filter.system_only')}</option>
              {members.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.display_name || m.email}
                </option>
              ))}
            </select>
            <select
              value={ledgerJobType}
              onChange={(e) => {
                setLedgerJobType(e.target.value);
                setLedgerPage(1);
              }}
            >
              <option value="">{t('ledger.filter.all_jobs')}</option>
              {JOB_KEYS.map((k) => (
                <option key={k} value={k}>
                  {jobLabel(k)}
                </option>
              ))}
            </select>
            <input
              type="search"
              placeholder={t('ledger.filter.model_search')}
              value={ledgerModelInput}
              onChange={(e) => setLedgerModelInput(e.target.value)}
            />
          </div>
        </div>

        {ledgerErr && <div className="alert-error">{ledgerErr}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>{t('ledger.col.time')}</th>
              <th>{t('ledger.col.member')}</th>
              <th>{t('ledger.col.model')}</th>
              <th>{t('ledger.col.job')}</th>
              <th>{t('ledger.col.tokens')}</th>
              <th>{t('ledger.col.asr_seconds')}</th>
            </tr>
          </thead>
          <tbody>
            {ledger.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {ledgerLoading ? t('common_ui.loading') : t('ledger.empty')}
                </td>
              </tr>
            )}
            {ledger.map((u) => (
              <tr key={u.id}>
                <td className="nowrap">{formatDateTime(u.created_at)}</td>
                <td>{u.user_display_name || u.user_email || t('ledger.system')}</td>
                <td>
                  <code>{u.model}</code>
                </td>
                <td>{jobLabel(u.job_type)}</td>
                <td>{i18n().formatNumber(u.total_tokens)}</td>
                <td>{i18n().formatNumber(u.asr_seconds)}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <PaginationBar
          page={ledgerPage}
          pageSize={ledgerPageSize}
          total={ledgerTotal}
          loading={ledgerLoading}
          onPageChange={setLedgerPage}
          onPageSizeChange={(n) => {
            setLedgerPageSize(n);
            setLedgerPage(1);
          }}
        />
      </div>
    </section>
  );
}
