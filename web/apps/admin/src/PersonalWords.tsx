import { useEffect, useState } from 'react';
import { api, ApiError, type MemberWord } from './api';
import { t } from './i18n';

const keyOf = (term: string) => term.toLowerCase().replace(/[\s_-]/gu, '');

export function PersonalWords({ userID }: { userID: string }) {
  const [words, setWords] = useState<MemberWord[]>([]);
  const [loading, setLoading] = useState(true);
  const [attempt, setAttempt] = useState(0);
  const [loadFailed, setLoadFailed] = useState(false);
  const [failedEdits, setFailedEdits] = useState<MemberWord[]>([]);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const [input, setInput] = useState('');
  const [editing, setEditing] = useState<MemberWord | null>(null);

  useEffect(() => {
    let current = true;
    setLoading(true);
    setLoadFailed(false);
    setError('');
    api.memberWords().then(({ terms }) => {
      if (current) setWords(terms);
    }).catch(() => {
      if (current) {
        setLoadFailed(true);
        setError(t('words.personal.load_error'));
      }
    }).finally(() => { if (current) setLoading(false); });
    return () => { current = false; };
  }, [attempt]);

  async function save(edits: MemberWord[]) {
    setSaving(true);
    setFailedEdits([]);
    setError('');
    try {
      const changes = edits.map((word) => ({
        ...word, if_revision: words.find((w) => keyOf(w.term) === keyOf(word.term))?.restore_revision ?? 0,
      }));
      setWords((await api.changeMemberWords(userID, changes)).terms);
      setEditing(null);
      setInput('');
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        await api.memberWords().then(({ terms }) => setWords(terms), () => {});
      }
      setFailedEdits(edits);
      setError(t('words.personal.save_error'));
    } finally {
      setSaving(false);
    }
  }

  function submit(event: React.FormEvent) {
    event.preventDefault();
    const term = input.trim();
    const key = keyOf(term);
    if (!key) return;
    const existing = words.find((w) => keyOf(w.term) === key);
    const rename = editing && keyOf(editing.term) !== key;
    if (rename && existing?.state === 'active') {
      setFailedEdits([]);
      setError(t('words.personal.duplicate_error'));
      return;
    }
    const updated: MemberWord = { ...(editing ?? existing), term, source: 'manual', state: 'active' };
    void save(rename ? [{ ...editing, state: 'removed' }, updated] : [updated]);
  }

  const personal = words.filter((w) => w.state === 'active' && ['manual', 'learned', 'auto'].includes(w.source));
  return (
    <div className="card">
      <form className="inline-form" onSubmit={submit}>
        <input aria-label={t('words.personal.term_label')} placeholder={t('words.personal.term_placeholder')} maxLength={256} required
          value={input} disabled={saving} onChange={(e) => { setInput(e.target.value); setFailedEdits([]); if (!loadFailed) setError(''); }} />
        <button className="btn-primary" disabled={loading || loadFailed || saving || !keyOf(input)}>
          {editing ? t('common_ui.save') : t('common_ui.add')}
        </button>
        {editing && <button type="button" className="btn-ghost" disabled={saving}
          onClick={() => { setEditing(null); setInput(''); setError(''); }}>{t('common_ui.cancel')}</button>}
      </form>
      {error && <p role="alert">{error}
        {loadFailed && <button className="btn-ghost small" onClick={() => setAttempt((n) => n + 1)}>{t('words.personal.reload')}</button>}
        {failedEdits.length > 0 && <button className="btn-ghost small" onClick={() => void save(failedEdits)}>{t('common_ui.retry')}</button>}
      </p>}
      {personal.length > 0 && <ul className="kv-list">
        {personal.map((word) => <li key={word.term}>
          <span>{word.term}</span>
          <div className="row-actions">
            <button className="btn-secondary small" disabled={saving} onClick={() => {
              setEditing(word); setInput(word.term); setError('');
            }}>{t('common_ui.edit')}</button>
            <button className="btn-ghost small" disabled={saving} onClick={() => void save([{ ...word, state: 'removed' }])}>{t('common_ui.remove')}</button>
          </div>
        </li>)}
      </ul>}
    </div>
  );
}
