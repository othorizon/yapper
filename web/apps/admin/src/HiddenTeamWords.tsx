import { useEffect, useState } from 'react';
import { api, type TeamVocabRow } from './api';
import { t } from './i18n';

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
      () => { if (current) setError(t('words.hidden.load_error')); },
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
      setNotice(t('words.hidden.restored', { term: word.term }));
    } catch {
      setError(t('words.hidden.restore_error', { term: word.term }));
    } finally {
      setRestoring('');
    }
  }

  return (
    <div className="card mt" data-testid="hidden-team-words">
      <h3>{t('words.hidden.title')}</h3>
      {error && <p role="alert">{error} {words === null &&
        <button className="btn-ghost small" onClick={() => setLoadingAttempt((n) => n + 1)}>{t('common_ui.retry')}</button>}
      </p>}
      {notice && <p role="status">{notice}</p>}
      {words === null && !error && <p className="muted small">{t('words.hidden.loading')}</p>}
      {words?.length === 0 && <p className="muted small">{t('words.hidden.empty')}</p>}
      {words && words.length > 0 && (
        <ul className="kv-list">
          {words.map((word) => (
            <li key={word.id}>
              <span>{word.term}</span>
              <button className="btn-secondary small" disabled={!!restoring} onClick={() => void restore(word)}>
                {t('action.restore')}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
