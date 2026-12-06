import { Fragment, useEffect, useState } from 'react';
import { api, type ProjectRow, type TeamMember, type UsageLedgerRow, type VoiceAssetRow } from './api';

const PAGE_SIZES = [20, 50, 100];

const PROJECT_STATUS_LABELS: Record<string, string> = {
  unassigned: '未归类',
  pending: '待处理',
  processing: '处理中',
  included: '已计入项目日报',
  filtered_non_work: '未计入项目日报',
  failed: '处理失败',
};

const SOURCE_LABELS: Record<string, string> = {
  dictation: '听写',
  voice_memo: '语音备注',
  recording: '录屏',
};

const JOB_LABELS: Record<string, string> = {
  asr: '语音识别',
  polish: '润色',
  translate: '翻译',
  vision: '图片识别',
  organize: '整理',
  memory: '项目记忆',
  vocab: '词库提取',
  report: '日报汇总',
};

function PaginationBar({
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
        共 {total.toLocaleString()} 条 · 第 {page} / {totalPages} 页
      </span>
      <div className="pagination-controls">
        <label className="small muted inline-label">
          每页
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
          上一页
        </button>
        <button
          type="button"
          className="btn-secondary small"
          disabled={loading || page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          下一页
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
    <section>
      <h2>用量与语音记录</h2>

      <div className="card">
        <div className="table-head-bar">
          <h3>团队语音记录</h3>
          <div className="filter-bar">
            <select
              value={assetUserId}
              onChange={(e) => {
                setAssetUserId(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">全部成员</option>
              {members.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.display_name || m.email}
                </option>
              ))}
            </select>
            <select
              aria-label="按项目筛选"
              value={assetProjectId}
              onChange={(e) => {
                setAssetProjectId(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">全部项目</option>
              <option value="unassigned">未归类</option>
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
              <option value="">全部来源</option>
              <option value="dictation">听写</option>
              <option value="voice_memo">语音备注</option>
              <option value="recording">录屏</option>
            </select>
            <select
              value={assetProjectStatus}
              onChange={(e) => {
                setAssetProjectStatus(e.target.value);
                setAssetsPage(1);
              }}
            >
              <option value="">全部状态</option>
              <option value="unassigned">未归类</option>
              <option value="pending">待处理</option>
              <option value="included">已计入项目日报</option>
              <option value="filtered_non_work">未计入项目日报</option>
            </select>
            <input
              type="search"
              placeholder="搜索内容或 App…"
              value={assetQueryInput}
              onChange={(e) => setAssetQueryInput(e.target.value)}
            />
          </div>
        </div>

        {assetsErr && <div className="alert-error">{assetsErr}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>时间</th>
              <th>成员</th>
              <th>来源 / App</th>
              <th>文本</th>
              <th>项目</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {assets.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {assetsLoading ? '正在加载…' : '暂无记录'}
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
                    <td className="nowrap">{new Date(v.timestamp).toLocaleString()}</td>
                    <td>{v.user_display_name || v.user_email || '—'}</td>
                    <td>
                      <div>{SOURCE_LABELS[v.source_type] || v.source_type}</div>
                      {v.app_name && <div className="muted small">{v.app_name}</div>}
                    </td>
                    <td>
                      <div className="clamp-2">{displayText}</div>
                    </td>
                    <td>
                      <div>{v.project_name || '未归类'}</div>
                      <span className="badge">
                        {PROJECT_STATUS_LABELS[v.project_memory_status || ''] || v.project_memory_status || '—'}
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
                        {isOpen ? '收起' : '展开'}
                      </button>
                    </td>
                  </tr>
                  {isOpen && (
                    <tr className="detail-row">
                      <td colSpan={6}>
                        <div className="asset-detail-grid">
                          <div>
                            <div className="muted small">识别原文</div>
                            <div className="detail-text">{v.raw_text || '—'}</div>
                          </div>
                          <div>
                            <div className="muted small">最终文字</div>
                            <div className="detail-text">{v.corrected_text || v.polished_text || '—'}</div>
                          </div>
                          {v.project_summary && (
                            <div>
                              <div className="muted small">计入项目日报的内容</div>
                              <div className="detail-text">{v.project_summary}</div>
                            </div>
                          )}
                          {(v.app_name || v.project_name || v.audio_path || v.audio_file_id) && (
                            <div className="row-actions">
                              <span className="muted small">
                                {[
                                  v.project_name ? `项目：${v.project_name}` : '未归类',
                                  v.app_name ? `App：${v.app_name}` : '',
                                  v.audio_path || v.audio_file_id ? '已保存录音' : '',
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
                                  {downloadingTakeId === v.take_id ? '正在下载…' : '下载录音'}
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
          <h3>模型调用记录</h3>
          <div className="filter-bar">
            <select
              value={ledgerUserId}
              onChange={(e) => {
                setLedgerUserId(e.target.value);
                setLedgerPage(1);
              }}
            >
              <option value="">全部</option>
              <option value="system">仅系统调用</option>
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
              <option value="">全部用途</option>
              {Object.entries(JOB_LABELS).map(([k, label]) => (
                <option key={k} value={k}>
                  {label}
                </option>
              ))}
            </select>
            <input
              type="search"
              placeholder="按模型名筛选…"
              value={ledgerModelInput}
              onChange={(e) => setLedgerModelInput(e.target.value)}
            />
          </div>
        </div>

        {ledgerErr && <div className="alert-error">{ledgerErr}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>时间</th>
              <th>成员</th>
              <th>模型</th>
              <th>用途</th>
              <th>Token</th>
              <th>语音时长（秒）</th>
            </tr>
          </thead>
          <tbody>
            {ledger.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {ledgerLoading ? '正在加载…' : '暂无记录'}
                </td>
              </tr>
            )}
            {ledger.map((u) => (
              <tr key={u.id}>
                <td className="nowrap">{new Date(u.created_at).toLocaleString()}</td>
                <td>{u.user_display_name || u.user_email || '系统调用'}</td>
                <td>
                  <code>{u.model}</code>
                </td>
                <td>{JOB_LABELS[u.job_type] || u.job_type}</td>
                <td>{u.total_tokens.toLocaleString()}</td>
                <td>{u.asr_seconds}</td>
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
