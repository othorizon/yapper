import { useEffect, useRef, useState } from 'react';
import { t } from '../i18n';

export function DeleteProjectDialog({
  projectName,
  onCancel,
  onConfirm,
}: {
  projectName: string;
  onCancel: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const cancelRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    // Safe default focus stays on Cancel (matching macOS destructive alert convention).
    cancelRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) onCancel();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [busy, onCancel]);

  async function runDelete() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await onConfirm();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  return (
    <div className="mw-backdrop" onClick={() => !busy && onCancel()} data-testid="delete-project-dialog">
      <div className="mw-sheet team-modal" role="alertdialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
        <div className="mw-sheet-head">
          <h2>{t('main.project.delete_confirm.title', { a: projectName })}</h2>
          <p className="mw-sheet-sub">{t('main.project.delete_confirm.message')}</p>
        </div>
        {error && <div className="team-error">{error}</div>}
        <div className="mw-sheet-foot">
          <button ref={cancelRef} type="button" onClick={onCancel} disabled={busy} data-testid="delete-project-cancel">
            {t('action.cancel')}
          </button>
          <button
            type="button"
            className="danger"
            disabled={busy}
            onClick={() => void runDelete()}
            data-testid="delete-project-confirm"
          >
            {t('main.project.delete_confirm.action')}
          </button>
        </div>
      </div>
    </div>
  );
}
