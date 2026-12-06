import { useEffect, useState } from 'react';
import { api, type TeamVocabRow } from './api';

type Word = Pick<TeamVocabRow, 'id' | 'term'>;

export function HiddenTeamWords() {
  const [words, setWords] = useState<Word[] | null>(null);
  const [loadingAttempt, setLoadingAttempt] = useState(0);
  const [restoring, setRestoring] = useState('');
  const [notice, setNotice] = useState('');
  const [error, setError] = useState('');

  useEffect(() => {
    let current = true;
    setError('');
    api.hiddenTeamWords().then(
      ({ terms }) => { if (current) setWords(terms); },
      () => { if (current) setError('无法加载已隐藏的团队词。'); },
    );
    return () => { current = false; };
  }, [loadingAttempt]);

  async function restore(word: Word) {
    setRestoring(word.id);
    setError('');
    setNotice('');
    try {
      await api.restoreTeamWord(word.id);
      setWords((previous) => previous?.filter((item) => item.id !== word.id) ?? []);
      setNotice(`已恢复「${word.term}」。`);
    } catch {
      setError(`无法恢复「${word.term}」。请重试。`);
    } finally {
      setRestoring('');
    }
  }

  return (
    <div className="card mt">
      <h3>我隐藏的团队词</h3>
      {error && <p role="alert">{error} {words === null &&
        <button className="btn-ghost small" onClick={() => setLoadingAttempt((n) => n + 1)}>重试</button>}
      </p>}
      {notice && <p role="status">{notice}</p>}
      {words === null && !error && <p className="muted small">加载中…</p>}
      {words?.length === 0 && <p className="muted small">没有隐藏的团队词。</p>}
      {words && words.length > 0 && (
        <ul className="kv-list">
          {words.map((word) => (
            <li key={word.id}>
              <span>{word.term}</span>
              <button className="btn-secondary small" disabled={!!restoring} onClick={() => void restore(word)}>
                恢复
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
