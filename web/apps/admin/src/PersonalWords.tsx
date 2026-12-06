import { useEffect, useState } from 'react';
import { api, ApiError, type MemberWord } from './api';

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
        setError('无法加载个人词库。');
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
      setError('无法保存更改。');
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
      setError('词库中已有这个词。请换一个词。');
      return;
    }
    const updated: MemberWord = { ...(editing ?? existing), term, source: 'manual', state: 'active' };
    void save(rename ? [{ ...editing, state: 'removed' }, updated] : [updated]);
  }

  const personal = words.filter((w) => w.state === 'active' && ['manual', 'learned', 'auto'].includes(w.source));
  return (
    <div className="card mt">
      <h3>个人词库</h3>
      <form className="inline-form" onSubmit={submit}>
        <input aria-label="词条" placeholder="词条（如 GitHub）" maxLength={256} required
          value={input} disabled={saving} onChange={(e) => { setInput(e.target.value); setFailedEdits([]); if (!loadFailed) setError(''); }} />
        <button className="btn-primary" disabled={loading || loadFailed || saving || !keyOf(input)}>
          {editing ? '保存' : '添加'}
        </button>
        {editing && <button type="button" className="btn-ghost" disabled={saving}
          onClick={() => { setEditing(null); setInput(''); setError(''); }}>取消</button>}
      </form>
      {error && <p role="alert">{error}
        {loadFailed && <button className="btn-ghost small" onClick={() => setAttempt((n) => n + 1)}>重新加载</button>}
        {failedEdits.length > 0 && <button className="btn-ghost small" onClick={() => void save(failedEdits)}>重试</button>}
      </p>}
      {personal.length > 0 && <ul className="kv-list">
        {personal.map((word) => <li key={word.term}>
          <span>{word.term}</span>
          <div className="row-actions">
            <button className="btn-secondary small" disabled={saving} onClick={() => {
              setEditing(word); setInput(word.term); setError('');
            }}>编辑</button>
            <button className="btn-ghost small" disabled={saving} onClick={() => void save([{ ...word, state: 'removed' }])}>移除</button>
          </div>
        </li>)}
      </ul>}
    </div>
  );
}
