import { useEffect, useState } from 'react';
import { api, type TeamVocabRow } from './api';

function parseSoundsLike(raw: string): string[] {
  return raw
    .split(/[,，、\n]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function AdminVocabSection({ onNotice }: { onNotice: (msg: string) => void }) {
  const [terms, setTerms] = useState<TeamVocabRow[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [queryInput, setQueryInput] = useState('');
  const [query, setQuery] = useState('');
  const [sourceFilter, setSourceFilter] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  // Add form
  const [newTerm, setNewTerm] = useState('');
  const [newSoundsLike, setNewSoundsLike] = useState('');

  // Inline edit state
  const [editingId, setEditingId] = useState<string | null>(null);
  const [editTerm, setEditTerm] = useState('');
  const [editSoundsLike, setEditSoundsLike] = useState('');

  useEffect(() => {
    const t = setTimeout(() => {
      setQuery(queryInput.trim());
      setPage(1);
    }, 300);
    return () => clearTimeout(t);
  }, [queryInput]);

  async function loadTerms() {
    setLoading(true);
    setError('');
    try {
      const res = await api.adminListTeamVocab({
        page,
        page_size: pageSize,
        q: query || undefined,
        source: sourceFilter || undefined,
      });
      setTerms(res.terms);
      setTotal(res.total);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadTerms();
  }, [page, pageSize, query, sourceFilter]);

  async function handleAdd(e: React.FormEvent) {
    e.preventDefault();
    const term = newTerm.trim();
    if (!term) return;
    setError('');
    try {
      await api.adminCreateTeamVocab({
        term,
        sounds_like: parseSoundsLike(newSoundsLike),
      });
      setNewTerm('');
      setNewSoundsLike('');
      onNotice(`已添加团队词条「${term}」`);
      await loadTerms();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function handleSaveEdit(id: string) {
    setError('');
    try {
      await api.adminUpdateTeamVocab(id, {
        term: editTerm.trim(),
        sounds_like: parseSoundsLike(editSoundsLike),
      });
      setEditingId(null);
      onNotice('团队词条已更新');
      await loadTerms();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function handleDelete(row: TeamVocabRow) {
    setError('');
    try {
      await api.adminDeleteTeamVocab(row.id);
      onNotice(`已删除团队词条「${row.term}」`);
      await loadTerms();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  const totalPages = Math.max(1, Math.ceil(total / pageSize));

  return (
    <section>
      <h2>团队词库</h2>
      <p className="muted small">
        团队词条会同步到成员词库，提高听写准确率。成员移除后仅对自己隐藏。
      </p>

      <div className="card">
        <h3>添加团队词条</h3>
        <form className="inline-form" onSubmit={(e) => void handleAdd(e)}>
          <input
            type="text"
            required
            placeholder="词条（如 Notion、Kubernetes）"
            value={newTerm}
            onChange={(e) => setNewTerm(e.target.value)}
          />
          <input
            type="text"
            placeholder="常被识别为（可选，逗号分隔）"
            value={newSoundsLike}
            onChange={(e) => setNewSoundsLike(e.target.value)}
          />
          <button className="btn-primary" type="submit">
            添加
          </button>
        </form>
      </div>

      <div className="card mt">
        <div className="table-head-bar">
          <h3>已有词条</h3>
          <div className="filter-bar">
            <select
              value={sourceFilter}
              onChange={(e) => {
                setSourceFilter(e.target.value);
                setPage(1);
              }}
            >
              <option value="">全部来源</option>
              <option value="team">自动提取</option>
              <option value="manual">手动添加</option>
            </select>
            <input
              type="search"
              placeholder="搜索词条…"
              value={queryInput}
              onChange={(e) => setQueryInput(e.target.value)}
            />
          </div>
        </div>

        {error && <div className="alert-error">{error}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>词条</th>
              <th>常被识别为</th>
              <th>来源</th>
              <th>出现次数</th>
              <th>更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {terms.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {loading ? '正在加载…' : '暂无团队词条'}
                </td>
              </tr>
            )}
            {terms.map((row) => {
              const isEdit = editingId === row.id;
              return (
                <tr key={row.id}>
                  <td>
                    {isEdit ? (
                      <input value={editTerm} onChange={(e) => setEditTerm(e.target.value)} />
                    ) : (
                      <strong>{row.term}</strong>
                    )}
                  </td>
                  <td>
                    {isEdit ? (
                      <input
                        value={editSoundsLike}
                        onChange={(e) => setEditSoundsLike(e.target.value)}
                        placeholder="逗号分隔"
                      />
                    ) : row.sounds_like.length > 0 ? (
                      row.sounds_like.join('、')
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </td>
                  <td>
                    <span className="badge">{row.source === 'manual' ? '手动添加' : '自动提取'}</span>
                  </td>
                  <td>{row.seen}</td>
                  <td className="nowrap">{new Date(row.updated_at).toLocaleString()}</td>
                  <td className="row-actions">
                    {isEdit ? (
                      <>
                        <button
                          type="button"
                          className="btn-primary small"
                          onClick={() => void handleSaveEdit(row.id)}
                        >
                          保存
                        </button>
                        <button
                          type="button"
                          className="btn-secondary small"
                          onClick={() => setEditingId(null)}
                        >
                          取消
                        </button>
                      </>
                    ) : (
                      <>
                        <button
                          type="button"
                          className="btn-secondary small"
                          onClick={() => {
                            setEditingId(row.id);
                            setEditTerm(row.term);
                            setEditSoundsLike(row.sounds_like.join(', '));
                          }}
                        >
                          编辑
                        </button>
                        <button
                          type="button"
                          className="btn-secondary small"
                          onClick={() => void handleDelete(row)}
                        >
                          删除
                        </button>
                      </>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>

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
                onChange={(e) => {
                  setPageSize(Number(e.target.value));
                  setPage(1);
                }}
              >
                <option value={20}>20</option>
                <option value={50}>50</option>
                <option value={100}>100</option>
              </select>
            </label>
            <button
              type="button"
              className="btn-secondary small"
              disabled={loading || page <= 1}
              onClick={() => setPage(page - 1)}
            >
              上一页
            </button>
            <button
              type="button"
              className="btn-secondary small"
              disabled={loading || page >= totalPages}
              onClick={() => setPage(page + 1)}
            >
              下一页
            </button>
          </div>
        </div>
      </div>
    </section>
  );
}
