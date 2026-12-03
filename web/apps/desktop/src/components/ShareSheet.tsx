import { useEffect, useState } from 'react';
import { t } from '../i18n';
import { teamApi, type TeamMember, type TeamShare } from '../team';

export function ShareSheet({
  kind,
  id,
  title,
  currentUserId,
  onClose,
  onChanged,
}: {
  kind: 'project' | 'item';
  id: string;
  title: string;
  currentUserId?: string;
  onClose: () => void;
  onChanged?: () => void;
}) {
  const [members, setMembers] = useState<TeamMember[]>([]);
  const [shares, setShares] = useState<TeamShare[]>([]);
  const [pickMember, setPickMember] = useState('');
  const [pickPerm, setPickPerm] = useState<'read' | 'write'>('read');
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let alive = true;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    Promise.all([
      teamApi.members(),
      kind === 'project' ? teamApi.projectShares(id) : teamApi.itemShares(id),
    ]).then(
      ([ms, sh]) => {
        if (!alive) return;
        setMembers(ms.filter((m) => m.id !== currentUserId));
        setShares(sh);
        setLoading(false);
      },
      (err) => {
        if (!alive) return;
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      },
    );
    return () => {
      alive = false;
      window.removeEventListener('keydown', onKey);
    };
  }, [kind, id, currentUserId, onClose]);

  async function addShare() {
    if (!pickMember || busy) return;
    setBusy(true);
    setError('');
    try {
      const list =
        kind === 'project'
          ? await teamApi.setProjectShare(id, pickMember, pickPerm)
          : await teamApi.setItemShare(id, pickMember, pickPerm);
      setShares(list);
      setPickMember('');
      onChanged?.();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function removeShare(targetUserId: string) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      if (kind === 'project') {
        await teamApi.removeProjectShare(id, targetUserId);
        setShares(await teamApi.projectShares(id));
      } else {
        await teamApi.removeItemShare(id, targetUserId);
        setShares(await teamApi.itemShares(id));
      }
      onChanged?.();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="mw-backdrop" onClick={onClose} data-testid="share-sheet">
      <div className="mw-sheet team-modal" onClick={(e) => e.stopPropagation()}>
        <div className="mw-sheet-head">
          <h2>
            {t('team.share.title')}: {title}
          </h2>
        </div>

        <div className="team-share-add">
          <select
            value={pickMember}
            onChange={(e) => setPickMember(e.target.value)}
            disabled={loading || busy}
            data-testid="share-member-select"
          >
            <option value="">{t('team.share.pick_member')}</option>
            {members.map((m) => (
              <option key={m.id} value={m.id}>
                {m.display_name || m.email} ({m.email})
              </option>
            ))}
          </select>
          <select
            value={pickPerm}
            onChange={(e) => setPickPerm(e.target.value as 'read' | 'write')}
            disabled={loading || busy}
            data-testid="share-perm-select"
          >
            <option value="read">{t('team.perm.read')}</option>
            <option value="write">{t('team.perm.write')}</option>
          </select>
          <button
            type="button"
            className="primary"
            disabled={!pickMember || busy}
            onClick={() => void addShare()}
            data-testid="share-add-btn"
          >
            {t('team.action.add')}
          </button>
        </div>

        {error && <div className="team-error">{error}</div>}

        <div className="team-share-list">
          {loading ? (
            <div className="team-muted">{t('settings.account.user.loading')}</div>
          ) : shares.length === 0 ? (
            <div className="team-muted">{t('team.share.private')}</div>
          ) : (
            shares.map((s) => (
              <div key={s.target_user_id} className="team-share-row">
                <div>
                  <div className="team-share-name">{s.display_name || s.email}</div>
                  <div className="team-share-meta">
                    {s.email} · {s.permission === 'write' ? t('team.perm.write') : t('team.perm.read')}
                  </div>
                </div>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => void removeShare(s.target_user_id)}
                >
                  {t('team.share.remove')}
                </button>
              </div>
            ))
          )}
        </div>

        <div className="mw-sheet-foot">
          <button type="button" onClick={onClose} data-testid="share-close-btn">
            {t('team.action.close')}
          </button>
        </div>
      </div>
    </div>
  );
}
