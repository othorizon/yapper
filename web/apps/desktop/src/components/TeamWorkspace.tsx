import { useEffect, useState } from 'react';
import { t } from '../i18n';
import {
  canEditTeamResource,
  canManageTeamShares,
  teamApi,
  type TeamBootstrap,
  type TeamItem,
  type TeamMCPToken,
  type TeamMember,
  type TeamProject,
  type TeamShare,
} from '../team';

export function TeamWorkspacePanel({
  bootstrap,
  onSignOut,
  onToast,
}: {
  bootstrap: TeamBootstrap;
  onSignOut: () => void;
  onToast: (msg: string) => void;
}) {
  const [view, setView] = useState<'items' | 'account'>('items');
  const [scope, setScope] = useState<'all' | 'mine' | 'shared'>('all');
  const [projects, setProjects] = useState<TeamProject[]>([]);
  const [selectedProject, setSelectedProject] = useState<string>('');
  const [items, setItems] = useState<TeamItem[]>([]);
  const [members, setMembers] = useState<TeamMember[]>([]);
  const [newProjectName, setNewProjectName] = useState('');
  const [newItemTitle, setNewItemTitle] = useState('');
  const [shareTarget, setShareTarget] = useState<{ kind: 'project' | 'item'; id: string; title: string } | null>(null);
  const [shares, setShares] = useState<TeamShare[]>([]);
  const [pickMember, setPickMember] = useState('');
  const [pickPerm, setPickPerm] = useState<'read' | 'write'>('read');

  const [mcpTokens, setMcpTokens] = useState<TeamMCPToken[]>([]);
  const [newTokenName, setNewTokenName] = useState('');
  const [freshToken, setFreshToken] = useState('');
  const [syncing, setSyncing] = useState(false);

  async function refresh() {
    try {
      const [pr, ir, mr] = await Promise.all([
        teamApi.projects(),
        teamApi.items(scope, selectedProject || undefined),
        teamApi.members(),
      ]);
      setProjects(pr);
      setItems(ir);
      setMembers(mr);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e));
    }
  }

  useEffect(() => {
    void refresh();
  }, [scope, selectedProject]);

  useEffect(() => {
    if (view === 'account') {
      void teamApi.mcpTokens().then((r) => setMcpTokens(r.tokens), () => {});
    }
  }, [view]);

  async function openShare(kind: 'project' | 'item', id: string, title: string) {
    setShareTarget({ kind, id, title });
    const list = kind === 'project' ? await teamApi.projectShares(id) : await teamApi.itemShares(id);
    setShares(list);
  }

  async function addShare() {
    if (!shareTarget || !pickMember) return;
    const list =
      shareTarget.kind === 'project'
        ? await teamApi.setProjectShare(shareTarget.id, pickMember, pickPerm)
        : await teamApi.setItemShare(shareTarget.id, pickMember, pickPerm);
    setShares(list);
    setPickMember('');
    await refresh();
  }

  async function revokeShare(targetUserId: string) {
    if (!shareTarget) return;
    if (shareTarget.kind === 'project') {
      await teamApi.removeProjectShare(shareTarget.id, targetUserId);
      setShares(await teamApi.projectShares(shareTarget.id));
    } else {
      await teamApi.removeItemShare(shareTarget.id, targetUserId);
      setShares(await teamApi.itemShares(shareTarget.id));
    }
    await refresh();
  }

  return (
    <div className="team-workspace">
      <div className="team-bar">
        <div className="team-tabs">
          <button className={view === 'items' ? 'active' : ''} onClick={() => setView('items')}>
            {t('team.tab.items')}
          </button>
          <button className={view === 'account' ? 'active' : ''} onClick={() => setView('account')}>
            {t('team.tab.account')}
          </button>
        </div>
        <div className="team-bar-right">
          <span className="team-user-pill">{bootstrap.user.display_name || bootstrap.user.email}</span>
          <button
            className="team-btn-secondary small"
            disabled={syncing}
            onClick={async () => {
              setSyncing(true);
              try {
                await teamApi.ossSyncNow(false);
                onToast(t('team.storage.synced'));
              } catch (e) {
                onToast(e instanceof Error ? e.message : String(e));
              } finally {
                setSyncing(false);
              }
            }}
          >
            {syncing ? t('team.storage.syncing') : t('team.storage.sync_now')}
          </button>
        </div>
      </div>

      {view === 'items' && (
        <div className="team-grid">
          <div className="team-col">
            <div className="team-col-head">{t('team.projects.title')}</div>
            <ul className="team-list">
              <li className={selectedProject === '' ? 'selected' : ''} onClick={() => setSelectedProject('')}>
                {t('team.projects.all')}
              </li>
              <li className={selectedProject === 'inbox' ? 'selected' : ''} onClick={() => setSelectedProject('inbox')}>
                {t('team.projects.inbox')}
              </li>
              {projects.map((p) => (
                <li
                  key={p.id}
                  className={selectedProject === p.id ? 'selected' : ''}
                  onClick={() => setSelectedProject(p.id)}
                >
                  <span>
                    <strong>{p.key}</strong> {p.name}
                    {p.permission !== 'owner' && (
                      <em className="team-badge">
                        {p.permission === 'write' ? t('team.perm.write') : t('team.perm.read')}
                      </em>
                    )}
                  </span>
                  {canManageTeamShares(p.permission) && (
                    <button
                      className="team-link-btn"
                      onClick={(e) => {
                        e.stopPropagation();
                        void openShare('project', p.id, p.name);
                      }}
                    >
                      {t('team.share.button')}
                    </button>
                  )}
                </li>
              ))}
            </ul>
            <form
              className="team-inline"
              onSubmit={async (e) => {
                e.preventDefault();
                if (!newProjectName.trim()) return;
                await teamApi.createProject(newProjectName.trim());
                setNewProjectName('');
                await refresh();
              }}
            >
              <input
                value={newProjectName}
                onChange={(e) => setNewProjectName(e.target.value)}
                placeholder={t('team.projects.new_placeholder')}
              />
              <button className="team-btn-secondary small" type="submit">
                {t('team.action.add')}
              </button>
            </form>
          </div>

          <div className="team-col">
            <div className="team-col-head">
              <span>{t('team.items.title')}</span>
              <div className="team-tabs">
                {(['all', 'mine', 'shared'] as const).map((sc) => (
                  <button key={sc} className={scope === sc ? 'active' : ''} onClick={() => setScope(sc)}>
                    {t(`team.scope.${sc}`)}
                  </button>
                ))}
              </div>
            </div>

            <form
              className="team-inline"
              onSubmit={async (e) => {
                e.preventDefault();
                if (!newItemTitle.trim()) return;
                await teamApi.createItem({
                  project_id: selectedProject && selectedProject !== 'inbox' ? selectedProject : undefined,
                  title: newItemTitle.trim(),
                  kind: 'task',
                });
                setNewItemTitle('');
                await refresh();
              }}
            >
              <input
                value={newItemTitle}
                onChange={(e) => setNewItemTitle(e.target.value)}
                placeholder={t('team.items.new_placeholder')}
              />
              <button className="team-btn-primary small" type="submit">
                {t('team.action.create')}
              </button>
            </form>

            <ul className="team-list">
              {items.map((it) => (
                <li key={it.id} className="team-item-row">
                  <div>
                    <div className="team-item-title">
                      <code>{it.item_code}</code> {it.title}
                      <em className="team-badge">{it.state}</em>
                      {it.permission !== 'owner' && (
                        <em className="team-badge">
                          {it.permission === 'write' ? t('team.perm.write') : t('team.perm.read')}
                        </em>
                      )}
                    </div>
                  </div>
                  <div className="team-row-actions">
                    {canEditTeamResource(it.permission) && it.state !== 'done' && (
                      <button
                        className="team-link-btn"
                        onClick={async () => {
                          await teamApi.updateItem(it.id, { state: 'done', expected_version: it.version });
                          await refresh();
                        }}
                      >
                        {t('team.items.mark_done')}
                      </button>
                    )}
                    {canManageTeamShares(it.permission) && (
                      <button className="team-link-btn" onClick={() => void openShare('item', it.id, it.title)}>
                        {t('team.share.button')}
                      </button>
                    )}
                  </div>
                </li>
              ))}
              {items.length === 0 && <li className="team-empty">{t('team.items.empty')}</li>}
            </ul>
          </div>
        </div>
      )}

      {view === 'account' && (
        <div className="team-account">
          <div className="team-card">
            <h3>{t('team.account.quota')}</h3>
            <p>
              Tokens: {bootstrap.quota.token_used.toLocaleString()} / {bootstrap.quota.token_limit.toLocaleString()}
            </p>
            <p>
              ASR: {bootstrap.quota.asr_seconds_used.toLocaleString()}s / {bootstrap.quota.asr_seconds_limit.toLocaleString()}s
            </p>
          </div>
          <div className="team-card">
            <h3>{t('team.account.models')}</h3>
            <p>ASR: <code>{bootstrap.models.defaults.asr}</code></p>
            <p>Text: <code>{bootstrap.models.defaults.polish}</code></p>
            <p>Vision: <code>{bootstrap.models.defaults.vision}</code></p>
          </div>
          <div className="team-card">
            <h3>{t('team.account.storage')}</h3>
            <p><code>{bootstrap.storage.user_prefix}/</code></p>
            <p className="team-archival-note">{t('team.archival.notice')}</p>
          </div>
          <div className="team-card">
            <h3>{t('team.account.mcp')}</h3>
            <p><code>{bootstrap.mcp.endpoint}</code></p>
            <form
              className="team-inline"
              onSubmit={async (e) => {
                e.preventDefault();
                const r = await teamApi.createMCPToken(newTokenName.trim() || 'Desktop Agent');
                setFreshToken(r.token);
                setNewTokenName('');
                setMcpTokens((await teamApi.mcpTokens()).tokens);
              }}
            >
              <input
                value={newTokenName}
                onChange={(e) => setNewTokenName(e.target.value)}
                placeholder={t('team.mcp.name_placeholder')}
              />
              <button className="team-btn-primary small" type="submit">
                {t('team.mcp.create')}
              </button>
            </form>
            {freshToken && <div className="team-token-box">{freshToken}</div>}
            <ul className="team-list">
              {mcpTokens.map((tk) => (
                <li key={tk.id}>
                  <span>{tk.name} (<code>{tk.token_prefix}…</code>)</span>
                  <button
                    className="team-link-btn"
                    onClick={async () => {
                      await teamApi.revokeMCPToken(tk.id);
                      setMcpTokens((await teamApi.mcpTokens()).tokens);
                    }}
                  >
                    {t('team.mcp.revoke')}
                  </button>
                </li>
              ))}
            </ul>
          </div>
          <button
            className="team-btn-secondary"
            onClick={async () => {
              await teamApi.logout();
              onSignOut();
            }}
          >
            {t('team.account.sign_out')}
          </button>
        </div>
      )}

      {shareTarget && (
        <div className="team-modal-backdrop" onClick={() => setShareTarget(null)}>
          <div className="team-modal" onClick={(e) => e.stopPropagation()}>
            <h3>{t('team.share.title')}: {shareTarget.title}</h3>
            <div className="team-inline">
              <select value={pickMember} onChange={(e) => setPickMember(e.target.value)}>
                <option value="">{t('team.share.pick_member')}</option>
                {members
                  .filter((m) => m.id !== bootstrap.user.id)
                  .map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.display_name || m.email}
                    </option>
                  ))}
              </select>
              <select value={pickPerm} onChange={(e) => setPickPerm(e.target.value as 'read' | 'write')}>
                <option value="read">{t('team.perm.read')}</option>
                <option value="write">{t('team.perm.write')}</option>
              </select>
              <button className="team-btn-primary small" onClick={() => void addShare()}>
                {t('team.action.add')}
              </button>
            </div>
            <ul className="team-list">
              {shares.map((s) => (
                <li key={s.target_user_id}>
                  <span>
                    {s.display_name || s.email} ({s.permission === 'write' ? t('team.perm.write') : t('team.perm.read')})
                  </span>
                  <button className="team-link-btn" onClick={() => void revokeShare(s.target_user_id)}>
                    {t('team.share.remove')}
                  </button>
                </li>
              ))}
              {shares.length === 0 && <li className="team-empty">{t('team.share.private')}</li>}
            </ul>
            <button className="team-btn-secondary small" onClick={() => setShareTarget(null)}>
              {t('team.action.close')}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
