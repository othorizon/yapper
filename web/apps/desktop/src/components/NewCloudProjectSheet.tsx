import { useEffect, useRef, useState } from 'react';
import { t } from '../i18n';
import { teamApi, type ProjectVisibility, type TeamProject } from '../team';

export function NewCloudProjectSheet({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: (project: TeamProject) => void;
}) {
  const [name, setName] = useState('');
  const [key, setKey] = useState('');
  const [description, setDescription] = useState('');
  const [visibility, setVisibility] = useState<ProjectVisibility>('private');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const nameRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    nameRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [busy, onClose]);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    const cleanName = name.trim();
    if (!cleanName || busy) return;
    setBusy(true);
    setError('');
    try {
      const p = await teamApi.createCloudProject(cleanName, key.trim() || undefined, description.trim() || undefined, visibility);
      onCreated(p);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  return (
    <div className="mw-backdrop" onClick={() => !busy && onClose()} data-testid="new-project-sheet">
      <form className="mw-sheet team-modal" onSubmit={(e) => void submit(e)} onClick={(e) => e.stopPropagation()}>
        <div className="mw-sheet-head">
          <h2>{t('main.new_project.title')}</h2>
          <p className="mw-sheet-sub">{t('main.new_project.subtitle')}</p>
        </div>

        <label className="team-field">
          <span>{t('team.projects.new_placeholder')}</span>
          <input
            ref={nameRef}
            type="text"
            required
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder={t('team.projects.new_placeholder')}
            disabled={busy}
            data-testid="new-project-name"
          />
        </label>

        <label className="team-field">
          <span>{t('main.new_project.key_label')}</span>
          <input
            type="text"
            value={key}
            maxLength={12}
            onChange={(e) => setKey(e.target.value.toUpperCase().replace(/[^A-Z0-9_-]/g, ''))}
            placeholder={t('main.new_project.key_placeholder')}
            disabled={busy}
            data-testid="new-project-key"
          />
        </label>

        <label className="team-field">
          <span>{t('main.project.description')}</span>
          <textarea
            rows={2}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            disabled={busy}
            data-testid="new-project-desc"
          />
        </label>

        <label className="team-field">
          <span>{t('team.visibility.title')}</span>
          <select
            value={visibility}
            onChange={(e) => setVisibility(e.target.value as ProjectVisibility)}
            disabled={busy}
            data-testid="new-project-visibility"
          >
            {(['private', 'invite_only', 'public'] as const).map((v) => (
              <option key={v} value={v}>
                {t(`team.visibility.${v}`)}
              </option>
            ))}
          </select>
          <span className="team-share-meta">{t(`team.visibility.${visibility}.detail`)}</span>
        </label>

        {error && <div className="team-error">{error}</div>}

        <div className="mw-sheet-foot">
          <button type="button" onClick={onClose} disabled={busy}>
            {t('action.cancel')}
          </button>
          <button type="submit" className="primary" disabled={busy || !name.trim()} data-testid="new-project-submit">
            {t('main.new_project.create')}
          </button>
        </div>
      </form>
    </div>
  );
}
