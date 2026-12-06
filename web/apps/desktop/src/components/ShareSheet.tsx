import { useEffect, useState } from 'react';
import { plural, t } from '../i18n';
import { teamApi, type ProjectVisibility, type TeamMember, type TeamShare } from '../team';

const VISIBILITIES: ProjectVisibility[] = ['public', 'invite_only', 'private'];

export function ShareSheet({
  kind,
  id,
  title,
  visibility: initialVisibility,
  dailyReport: initialDailyReport,
  overview: initialOverview,
  currentUserId,
  onClose,
  onChanged,
}: {
  kind: 'project' | 'item';
  id: string;
  title: string;
  /** A cloud project's visibility; the owner can change it here. Members only matter while invite_only. */
  visibility?: ProjectVisibility;
  /** A cloud project's daily report switch; the owner can change it here. */
  dailyReport?: boolean;
  /** A cloud project's standing overview switch; the owner can change it here. */
  overview?: boolean;
  currentUserId?: string;
  onClose: () => void;
  onChanged?: () => void;
}) {
  const [visibility, setVisibility] = useState<ProjectVisibility | undefined>(initialVisibility);
  // A widening change waiting for the owner to confirm, with how many entries it would expose.
  const [pendingVisibility, setPendingVisibility] = useState<{ to: ProjectVisibility; affected: number } | null>(null);
  const [dailyReport, setDailyReport] = useState<boolean | undefined>(initialDailyReport);
  const [overview, setOverview] = useState<boolean | undefined>(initialOverview);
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

  async function changeVisibility(to: ProjectVisibility, confirm = false) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const r = await teamApi.setCloudProjectVisibility(id, to, confirm);
      if (r.confirm_required) {
        if (r.affected > 0) setPendingVisibility({ to, affected: r.affected });
        else await teamApi.setCloudProjectVisibility(id, to, true).then(() => setVisibility(to));
      } else {
        setVisibility(r.project.visibility ?? to);
        setPendingVisibility(null);
      }
      onChanged?.();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function changeDailyReport(on: boolean) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const p = await teamApi.setCloudProjectDailyReport(id, on);
      setDailyReport(p.daily_report_enabled ?? on);
      onChanged?.();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function changeOverview(on: boolean) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const p = await teamApi.setCloudProjectOverview(id, on);
      setOverview(p.overview_enabled ?? on);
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

        {kind === 'project' && visibility && (
          <div className="team-visibility" role="radiogroup" aria-label={t('team.visibility.title')} data-testid="project-visibility">
            <div className="team-visibility-head">{t('team.visibility.title')}</div>
            {VISIBILITIES.map((v) => (
              <label key={v} className="team-visibility-row">
                <input
                  type="radio"
                  name="project-visibility"
                  checked={visibility === v}
                  disabled={busy || pendingVisibility !== null}
                  onChange={() => void changeVisibility(v)}
                  data-testid={`visibility-${v}`}
                />
                <span>
                  <span className="team-share-name">{t(`team.visibility.${v}`)}</span>
                  <span className="team-share-meta">{t(`team.visibility.${v}.detail`)}</span>
                </span>
              </label>
            ))}
            {pendingVisibility && (
              <div className="team-visibility-confirm" role="alertdialog" data-testid="visibility-confirm">
                <div className="team-share-name">{t('team.visibility.confirm.title', { a: title })}</div>
                <div className="team-share-meta">{plural('team.visibility.confirm.detail', pendingVisibility.affected)}</div>
                <div className="team-visibility-actions">
                  <button type="button" disabled={busy} onClick={() => setPendingVisibility(null)}>
                    {t('action.cancel')}
                  </button>
                  <button
                    type="button"
                    className="primary"
                    disabled={busy}
                    onClick={() => void changeVisibility(pendingVisibility.to, true)}
                    data-testid="visibility-confirm-btn"
                  >
                    {t('team.visibility.confirm.change')}
                  </button>
                </div>
              </div>
            )}
          </div>
        )}

        {kind === 'project' && dailyReport !== undefined && (
          <div className="team-visibility" data-testid="project-daily-report">
            <label className="team-visibility-row">
              <input
                type="checkbox"
                checked={dailyReport}
                disabled={busy}
                onChange={(e) => void changeDailyReport(e.target.checked)}
                data-testid="daily-report-switch"
              />
              <span>
                <span className="team-share-name">{t('team.daily_report.title')}</span>
                <span className="team-share-meta">{t('team.daily_report.detail')}</span>
              </span>
            </label>
          </div>
        )}

        {kind === 'project' && overview !== undefined && (
          <div className="team-visibility" data-testid="project-overview">
            <label className="team-visibility-row">
              <input
                type="checkbox"
                checked={overview}
                disabled={busy}
                onChange={(e) => void changeOverview(e.target.checked)}
                data-testid="overview-switch"
              />
              <span>
                <span className="team-share-name">{t('team.overview.title')}</span>
                <span className="team-share-meta">{t('team.overview.detail')}</span>
              </span>
            </label>
          </div>
        )}

        {(kind === 'item' || !visibility || visibility === 'invite_only') && (
        <>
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
            <div className="team-muted">{kind === 'project' ? t('team.share.no_invites') : t('team.share.private')}</div>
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
        </>
        )}

        <div className="mw-sheet-foot">
          <button type="button" onClick={onClose} data-testid="share-close-btn">
            {t('team.action.close')}
          </button>
        </div>
      </div>
    </div>
  );
}
