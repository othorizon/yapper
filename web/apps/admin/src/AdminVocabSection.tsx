import { useEffect, useState } from 'react';
import { api, type TeamVocabRow } from './api';
import { PaginationBar } from './AdminAssetsSection';
import { formatDateTime, i18n, t } from './i18n';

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
      onNotice(t('admin_vocab.added', { term }));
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
      onNotice(t('admin_vocab.updated'));
      await loadTerms();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function handleDelete(row: TeamVocabRow) {
    setError('');
    try {
      await api.adminDeleteTeamVocab(row.id);
      onNotice(t('admin_vocab.deleted', { term: row.term }));
      await loadTerms();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <section data-testid="section-admin-vocab">
      <h2>{t('admin_vocab.title')}</h2>
      <p className="muted small">{t('admin_vocab.desc')}</p>

      <div className="card">
        <h3>{t('admin_vocab.add_title')}</h3>
        <form className="inline-form" onSubmit={(e) => void handleAdd(e)}>
          <input
            type="text"
            required
            placeholder={t('admin_vocab.term_placeholder')}
            value={newTerm}
            onChange={(e) => setNewTerm(e.target.value)}
          />
          <input
            type="text"
            placeholder={t('admin_vocab.sounds_like_placeholder')}
            value={newSoundsLike}
            onChange={(e) => setNewSoundsLike(e.target.value)}
          />
          <button className="btn-primary" type="submit">
            {t('common_ui.add')}
          </button>
        </form>
      </div>

      <div className="card mt">
        <div className="table-head-bar">
          <h3>{t('admin_vocab.list_title')}</h3>
          <div className="filter-bar">
            <select
              value={sourceFilter}
              onChange={(e) => {
                setSourceFilter(e.target.value);
                setPage(1);
              }}
            >
              <option value="">{t('admin_vocab.filter.all_sources')}</option>
              <option value="team">{t('admin_vocab.source.auto')}</option>
              <option value="manual">{t('admin_vocab.source.manual')}</option>
            </select>
            <input
              type="search"
              placeholder={t('admin_vocab.search')}
              value={queryInput}
              onChange={(e) => setQueryInput(e.target.value)}
            />
          </div>
        </div>

        {error && <div className="alert-error">{error}</div>}
        <table className="table">
          <thead>
            <tr>
              <th>{t('admin_vocab.col.term')}</th>
              <th>{t('admin_vocab.col.sounds_like')}</th>
              <th>{t('admin_vocab.col.source')}</th>
              <th>{t('admin_vocab.col.seen')}</th>
              <th>{t('admin_vocab.col.updated')}</th>
              <th>{t('admin_vocab.col.actions')}</th>
            </tr>
          </thead>
          <tbody>
            {terms.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  {loading ? t('common_ui.loading') : t('admin_vocab.empty')}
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
                        placeholder={t('admin_vocab.comma_separated')}
                      />
                    ) : row.sounds_like.length > 0 ? (
                      row.sounds_like.join(t('common_ui.list_sep'))
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </td>
                  <td>
                    <span className="badge">
                      {row.source === 'manual' ? t('admin_vocab.source.manual') : t('admin_vocab.source.auto')}
                    </span>
                  </td>
                  <td>{i18n().formatNumber(row.seen)}</td>
                  <td className="nowrap">{formatDateTime(row.updated_at)}</td>
                  <td className="row-actions">
                    {isEdit ? (
                      <>
                        <button
                          type="button"
                          className="btn-primary small"
                          onClick={() => void handleSaveEdit(row.id)}
                        >
                          {t('common_ui.save')}
                        </button>
                        <button
                          type="button"
                          className="btn-secondary small"
                          onClick={() => setEditingId(null)}
                        >
                          {t('common_ui.cancel')}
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
                          {t('common_ui.edit')}
                        </button>
                        <button
                          type="button"
                          className="btn-secondary small"
                          onClick={() => void handleDelete(row)}
                        >
                          {t('common_ui.delete')}
                        </button>
                      </>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>

        <PaginationBar
          page={page}
          pageSize={pageSize}
          total={total}
          loading={loading}
          onPageChange={setPage}
          onPageSizeChange={(n) => {
            setPageSize(n);
            setPage(1);
          }}
        />
      </div>
    </section>
  );
}
