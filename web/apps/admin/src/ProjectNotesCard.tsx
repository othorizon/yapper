import { useEffect, useState } from 'react';
import { api, type ProjectNoteRow, type ProjectRow } from './api';
import { formatDateTime, t } from './i18n';

export function canDeleteProjectNote(
  note: Pick<ProjectNoteRow, 'author_id' | 'can_delete'>,
  project: Pick<ProjectRow, 'permission'>,
  currentUserId: string,
): boolean {
  if (typeof note.can_delete === 'boolean') return note.can_delete;
  return project.permission === 'owner' || (!!note.author_id && note.author_id === currentUserId);
}

/**
 * Read-only list of project notes saved by agents via MCP.
 * Only a note's author or the project owner sees the delete button.
 */
export function ProjectNotesCard({
  project,
  currentUserId,
}: {
  project: ProjectRow;
  currentUserId: string;
}) {
  const [notes, setNotes] = useState<ProjectNoteRow[]>([]);
  const [loading, setLoading] = useState(true);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [error, setError] = useState('');

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError('');
    setNotes([]);
    void api
      .listProjectNotes(project.id)
      .then((res) => {
        if (active) setNotes(res.notes ?? []);
      })
      .catch((err) => {
        if (active) setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [project.id]);

  async function handleDelete(noteId: string) {
    setDeletingId(noteId);
    setError('');
    try {
      await api.deleteProjectNote(project.id, noteId);
      setNotes((prev) => prev.filter((n) => n.id !== noteId));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setDeletingId(null);
    }
  }

  return (
    <div className="card" data-testid="project-notes-card">
      <h3>{t('notes.title')}</h3>
      {error && <div className="alert-error">{error}</div>}
      {loading ? (
        <p className="muted small">{t('common_ui.loading')}</p>
      ) : notes.length === 0 ? (
        <p className="muted small">{t('notes.empty')}</p>
      ) : (
        <ul className="note-list">
          {notes.map((note) => {
            const canDelete = canDeleteProjectNote(note, project, currentUserId);
            const meta = [note.author_name, formatDateTime(note.created_at)].filter(Boolean).join(' · ');
            return (
              <li key={note.id} className="note-row">
                <div className="note-body">
                  {note.title && <div className="note-title">{note.title}</div>}
                  <div className="note-content">{note.content}</div>
                  {meta && <div className="muted small note-meta">{meta}</div>}
                </div>
                {canDelete && (
                  <div className="row-actions">
                    <button
                      type="button"
                      className="btn-ghost small"
                      disabled={deletingId === note.id}
                      onClick={() => void handleDelete(note.id)}
                    >
                      {deletingId === note.id ? t('notes.deleting') : t('common_ui.delete')}
                    </button>
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
