import { useEffect, useState } from 'react';
import {
  api,
  ApiError,
  buildMCPClientConfig,
  formatQuotaPercent,
  type AuthProviders,
  type BootstrapData,
  type ItemRow,
  type MCPTokenInfo,
  type ProjectRow,
  type ProjectVisibility,
  type ProviderSettings,
  type ShareEntry,
  type StructureLevel,
  type TeamMember,
  type UserRow,
} from './api';
import { AdminAssetsSection } from './AdminAssetsSection';
import { AdminProjectsSection } from './AdminProjectsSection';
import { PersonalWords } from './PersonalWords';
import { HiddenTeamWords } from './HiddenTeamWords';
import { AdminVocabSection } from './AdminVocabSection';
import { ClientDownloadsSection, useLatestClientRelease } from './ClientDownloads';
import { formatVersionLabel } from './releases';
import { DailyReportsSection } from './DailyReportsSection';
import { DictationHistorySection } from './DictationHistorySection';
import { ProjectNotesCard } from './ProjectNotesCard';
import { liveSelection } from './projectSelection';
import { formatDateTime, i18n, savedLangPick, t, type LangPick } from './i18n';
import { LanguagePicker } from './LanguagePicker';
import {
  ProjectDailyReportSwitch,
  ProjectOverviewSwitch,
  ProjectVisibilityPicker,
  VISIBILITY_VALUES,
  visibilityLabel,
} from './ProjectVisibility';

type Tab =
  | 'overview'
  | 'dictations'
  | 'personal-words'
  | 'items'
  | 'reports'
  | 'mcp'
  | 'downloads'
  | 'admin-projects'
  | 'admin-users'
  | 'admin-provider'
  | 'admin-assets'
  | 'admin-vocab';

export default function App() {
  const [providers, setProviders] = useState<AuthProviders | null>(null);
  const [boot, setBoot] = useState<BootstrapData | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [sessionUnavailable, setSessionUnavailable] = useState(false);
  const [tab, setTab] = useState<Tab>('overview');
  // Changing it re-renders the whole portal in the new language.
  const [langPick, setLangPickState] = useState<LangPick>(savedLangPick);
  const clientRelease = useLatestClientRelease(Boolean(boot));

  // Dev login form
  const [devEmail, setDevEmail] = useState('');
  const [devName, setDevName] = useState('');

  // Member data
  const [projects, setProjects] = useState<ProjectRow[]>([]);
  const [items, setItems] = useState<ItemRow[]>([]);
  const [members, setMembers] = useState<TeamMember[]>([]);
  const [itemScope, setItemScope] = useState<'all' | 'mine' | 'shared'>('all');
  const [selectedProject, setSelectedProject] = useState<string>('');
  const [newProjName, setNewProjName] = useState('');
  const [newProjVisibility, setNewProjVisibility] = useState<ProjectVisibility>('private');
  const [newItemTitle, setNewItemTitle] = useState('');
  const [newItemBody, setNewItemBody] = useState('');
  const [selectedItemIds, setSelectedItemIds] = useState<Set<string>>(new Set());
  const [lastSelectedIdx, setLastSelectedIdx] = useState<number | null>(null);
  const [itemMenu, setItemMenu] = useState<{ x: number; y: number; targets: ItemRow[] } | null>(null);
  const [shareTarget, setShareTarget] = useState<{ kind: 'project' | 'item'; id: string; title: string } | null>(null);
  const [shares, setShares] = useState<ShareEntry[]>([]);
  const [shareUserId, setShareUserId] = useState('');
  const [sharePerm, setSharePerm] = useState<'read' | 'write'>('read');

  // MCP tokens
  const [mcpTokens, setMcpTokens] = useState<MCPTokenInfo[]>([]);
  const [mcpEndpoint, setMcpEndpoint] = useState('');
  const [newTokenName, setNewTokenName] = useState('');
  const [createdToken, setCreatedToken] = useState('');

  // Admin data
  const [adminUsers, setAdminUsers] = useState<UserRow[]>([]);
  const [adminProjects, setAdminProjects] = useState<ProjectRow[]>([]);
  const [providerCfg, setProviderCfg] = useState<ProviderSettings | null>(null);
  const [providerKeyInput, setProviderKeyInput] = useState('');
  const [savingPrefs, setSavingPrefs] = useState(false);
  const [notice, setNotice] = useState('');

  async function loadSession() {
    setLoading(true);
    setSessionUnavailable(false);
    setError('');
    try {
      setProviders(await api.providers());
      setBoot(await api.bootstrap());
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) {
        setBoot(null);
        if (e.status === 403) setError(e.message);
      } else {
        setSessionUnavailable(true);
      }
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadSession();
  }, []);

  useEffect(() => {
    if (!boot) return;
    if (tab === 'items') {
      void refreshItems();
    } else if (tab === 'reports') {
      void Promise.all([api.listProjects(), api.teamMembers()]).then(([pr, mr]) => {
        setProjects(pr.projects);
        setMembers(mr.members);
      });
    } else if (tab === 'mcp') {
      void refreshMCP();
    } else if (tab === 'admin-projects' && boot.user.role === 'admin') {
      void api.teamMembers().then((r) => setMembers(r.members));
    } else if (tab === 'admin-users' && boot.user.role === 'admin') {
      void api.adminListUsers().then((r) => setAdminUsers(r.users));
    } else if (tab === 'admin-provider' && boot.user.role === 'admin') {
      void api.adminGetProvider().then((r) => setProviderCfg(r.provider));
    } else if (tab === 'admin-assets' && boot.user.role === 'admin') {
      void Promise.all([api.teamMembers(), api.adminListProjects()]).then(([mr, pr]) => {
        setMembers(mr.members);
        setAdminProjects(pr.projects);
      });
    }
  }, [boot, tab, itemScope, selectedProject]);

  useEffect(() => {
    setSelectedItemIds(new Set());
    setLastSelectedIdx(null);
    setItemMenu(null);
  }, [tab, itemScope, selectedProject]);

  useEffect(() => {
    if (!itemMenu) return;
    const close = () => setItemMenu(null);
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') close();
    };
    window.addEventListener('click', close);
    window.addEventListener('scroll', close, true);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('click', close);
      window.removeEventListener('scroll', close, true);
      window.removeEventListener('keydown', onKey);
    };
  }, [itemMenu]);

  async function refreshItems() {
    const [pr, ir, mr] = await Promise.all([
      api.listProjects(),
      api.listItems({ scope: itemScope, project_id: selectedProject || undefined }),
      api.teamMembers(),
    ]);
    setProjects(pr.projects);
    setItems(ir.items);
    setMembers(mr.members);
    const liveIds = new Set(ir.items.map((it) => it.id));
    setSelectedItemIds((prev) => {
      const next = new Set<string>();
      for (const id of prev) {
        if (liveIds.has(id)) next.add(id);
      }
      return next.size === prev.size ? prev : next;
    });
    // The selected project was deleted (or is no longer visible): show Unassigned.
    const next = liveSelection(selectedProject, pr.projects, 'inbox');
    if (next !== selectedProject) setSelectedProject(next);
  }

  function canProjectSharePortalItem(it: ItemRow): boolean {
    return it.permission === 'owner' && !!it.project_id && it.state !== 'discarded';
  }

  function toggleItemSelection(idx: number, it: ItemRow, opts: { shift?: boolean; toggle?: boolean }) {
    setSelectedItemIds((prev) => {
      const next = new Set(prev);
      if (opts.shift && lastSelectedIdx !== null) {
        const [lo, hi] = idx < lastSelectedIdx ? [idx, lastSelectedIdx] : [lastSelectedIdx, idx];
        for (let k = lo; k <= hi; k++) {
          if (items[k]) next.add(items[k].id);
        }
      } else if (opts.toggle) {
        if (next.has(it.id)) next.delete(it.id);
        else next.add(it.id);
      } else {
        next.clear();
        next.add(it.id);
      }
      return next;
    });
    setLastSelectedIdx(idx);
  }

  async function applyProjectShare(targets: ItemRow[], shared: boolean) {
    const ids = targets.filter(canProjectSharePortalItem).map((it) => it.id);
    setItemMenu(null);
    if (ids.length === 0) return;
    try {
      await api.setItemsProjectShared(ids, shared);
      await refreshItems();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  async function refreshMCP() {
    const r = await api.listMCPTokens();
    setMcpEndpoint(r.mcp_endpoint);
    setMcpTokens(r.tokens);
  }

  async function openShareModal(kind: 'project' | 'item', id: string, title: string) {
    setShareTarget({ kind, id, title });
    const r = kind === 'project' ? await api.listProjectShares(id) : await api.listItemShares(id);
    setShares(r.shares);
  }

  async function addShare() {
    if (!shareTarget || !shareUserId) return;
    const r =
      shareTarget.kind === 'project'
        ? await api.upsertProjectShare(shareTarget.id, shareUserId, sharePerm)
        : await api.upsertItemShare(shareTarget.id, shareUserId, sharePerm);
    setShares(r.shares);
    setShareUserId('');
    await refreshItems();
  }

  async function removeShare(targetUserId: string) {
    if (!shareTarget) return;
    if (shareTarget.kind === 'project') {
      await api.removeProjectShare(shareTarget.id, targetUserId);
      setShares((await api.listProjectShares(shareTarget.id)).shares);
    } else {
      await api.removeItemShare(shareTarget.id, targetUserId);
      setShares((await api.listItemShares(shareTarget.id)).shares);
    }
    await refreshItems();
  }

  // The project whose settings are open; members only matter while it is invite-only.
  const settingsProject = shareTarget?.kind === 'project' ? projects.find((p) => p.id === shareTarget.id) : undefined;
  const showMembers = shareTarget?.kind === 'item' || settingsProject?.visibility === 'invite_only';
  const activeProject =
    selectedProject && selectedProject !== 'inbox' ? projects.find((p) => p.id === selectedProject) : undefined;

  const structureLevel: StructureLevel = boot?.preferences?.structure_level ?? boot?.user.structure_level ?? 'standard';
  const highStructureModel = boot?.models.defaults.structure_high || 'qwen3.8-max';

  async function handleStructureLevelChange(next: StructureLevel) {
    if (!boot || next === structureLevel || savingPrefs) return;
    setSavingPrefs(true);
    try {
      const res = await api.updatePreferences({ structure_level: next });
      setBoot((prev) =>
        prev
          ? {
              ...prev,
              preferences: res.preferences,
              user: { ...prev.user, structure_level: res.preferences.structure_level },
            }
          : prev,
      );
      setNotice(t('app.overview.structure_level_saved'));
    } catch {
      setNotice(t('app.overview.structure_level_failed'));
    } finally {
      setSavingPrefs(false);
    }
  }

  if (loading) {
    return <div className="center-shell">{t('common_ui.loading')}</div>;
  }

  if (sessionUnavailable) {
    return (
      <div className="center-shell">
        <div className="login-card">
          <p role="alert">{t('app.session_unavailable')}</p>
          <button className="btn-secondary" data-testid="session-retry" onClick={() => void loadSession()}>{t('common_ui.retry')}</button>
        </div>
      </div>
    );
  }

  if (!boot) {
    return (
      <div className="center-shell">
        <div className="login-card">
          <div className="login-brand">
            <img className="brand-logo" src="/yapper-logo.png" alt="Yapper" width={48} height={48} />
            <div>
              <h1>Yapper</h1>
              <p className="slogan">You yap. We type.</p>
            </div>
          </div>
          <p className="muted">{t('app.login.subtitle')}</p>
          {error && <div className="alert-error">{error}</div>}
          {providers?.oidc_enabled && (
            <a className="btn-primary full" data-testid="login-oidc" href="/auth/login?return_to=/">
              {t('app.login.oidc')}
            </a>
          )}
          {providers?.dev_local_auth && (
            <form
              className="dev-form"
              onSubmit={async (e) => {
                e.preventDefault();
                setError('');
                try {
                  await api.devLogin(devEmail, devName);
                  await loadSession();
                } catch (err) {
                  setError(err instanceof Error ? err.message : String(err));
                }
              }}
            >
              <div className="divider">{t('app.login.dev_divider')}</div>
              <input
                type="email"
                required
                placeholder={t('app.login.email')}
                value={devEmail}
                onChange={(e) => setDevEmail(e.target.value)}
              />
              <input
                type="text"
                placeholder={t('app.login.name_optional')}
                value={devName}
                onChange={(e) => setDevName(e.target.value)}
              />
              <button className="btn-secondary full" type="submit">
                {t('app.login.submit')}
              </button>
            </form>
          )}
          <LanguagePicker value={langPick} onChange={setLangPickState} />
        </div>
      </div>
    );
  }

  const isAdmin = boot.user.role === 'admin';

  return (
    <div className="layout">
      <aside className="sidebar">
        <div className="brand">
          <img className="brand-logo-sm" src="/yapper-logo.png" alt="Yapper" width={28} height={28} />
          <div className="brand-text">
            <span>Yapper</span>
            <small>You yap. We type.</small>
          </div>
        </div>
        <nav>
          <button data-testid="nav-overview" className={tab === 'overview' ? 'active' : ''} onClick={() => setTab('overview')}>
            {t('nav.overview')}
          </button>
          <button data-testid="nav-dictations" className={tab === 'dictations' ? 'active' : ''} onClick={() => setTab('dictations')}>
            {t('nav.dictations')}
          </button>
          <button data-testid="nav-personal-words" className={tab === 'personal-words' ? 'active' : ''} onClick={() => setTab('personal-words')}>
            {t('nav.personal_words')}
          </button>
          <button data-testid="nav-items" className={tab === 'items' ? 'active' : ''} onClick={() => setTab('items')}>
            {t('nav.projects_items')}
          </button>
          <button data-testid="nav-reports" className={tab === 'reports' ? 'active' : ''} onClick={() => setTab('reports')}>
            {t('nav.reports')}
          </button>
          <button data-testid="nav-mcp" className={tab === 'mcp' ? 'active' : ''} onClick={() => setTab('mcp')}>
            {t('nav.mcp')}
          </button>
          <button
            data-testid="nav-downloads"
            className={`nav-item-row ${tab === 'downloads' ? 'active' : ''}`}
            onClick={() => setTab('downloads')}
          >
            <span>{t('nav.downloads')}</span>
            {clientRelease.release?.version && (
              <span className="nav-version-badge">{formatVersionLabel(clientRelease.release.version)}</span>
            )}
          </button>
          {isAdmin && (
            <>
              <div className="nav-section">{t('nav.admin_section')}</div>
              <button data-testid="nav-admin-projects" className={tab === 'admin-projects' ? 'active' : ''} onClick={() => setTab('admin-projects')}>
                {t('nav.admin_projects')}
              </button>
              <button data-testid="nav-admin-users" className={tab === 'admin-users' ? 'active' : ''} onClick={() => setTab('admin-users')}>
                {t('nav.admin_users')}
              </button>
              <button data-testid="nav-admin-provider" className={tab === 'admin-provider' ? 'active' : ''} onClick={() => setTab('admin-provider')}>
                {t('nav.admin_provider')}
              </button>
              <button data-testid="nav-admin-assets" className={tab === 'admin-assets' ? 'active' : ''} onClick={() => setTab('admin-assets')}>
                {t('nav.admin_assets')}
              </button>
              <button data-testid="nav-admin-vocab" className={tab === 'admin-vocab' ? 'active' : ''} onClick={() => setTab('admin-vocab')}>
                {t('nav.admin_vocab')}
              </button>
            </>
          )}
        </nav>
        <div className="sidebar-footer">
          <div className="user-name">{boot.user.display_name || boot.user.email}</div>
          <div className="muted small">{isAdmin ? t('app.role.admin') : t('app.role.member')}</div>
          <button
            className="btn-ghost small"
            onClick={async () => {
              await api.logout();
              setBoot(null);
            }}
          >
            {t('app.sign_out')}
          </button>
          <LanguagePicker value={langPick} onChange={setLangPickState} />
        </div>
      </aside>

      <main className="content">
        {notice && (
          <div className="notice" onClick={() => setNotice('')}>
            {notice}
          </div>
        )}

        {tab === 'overview' && (
          <section data-testid="section-overview">
            <h2>{t('app.overview.title')}</h2>
            <div className="cards-grid">
              <div className="card">
                <div className="card-label">{t('app.overview.token_quota')}</div>
                <div className="card-metric">
                  {i18n().formatNumber(boot.quota.token_used)} / {i18n().formatNumber(boot.quota.token_limit)}
                </div>
                <div className="bar">
                  <div
                    className="bar-fill"
                    style={{ width: `${formatQuotaPercent(boot.quota.token_used, boot.quota.token_limit)}%` }}
                  />
                </div>
              </div>
              <div className="card">
                <div className="card-label">{t('app.overview.asr_quota')}</div>
                <div className="card-metric">
                  {i18n().formatNumber(boot.quota.asr_seconds_used)} / {i18n().formatNumber(boot.quota.asr_seconds_limit)}
                </div>
                <div className="bar">
                  <div
                    className="bar-fill"
                    style={{ width: `${formatQuotaPercent(boot.quota.asr_seconds_used, boot.quota.asr_seconds_limit)}%` }}
                  />
                </div>
              </div>
              <div className="card">
                <div className="card-label">{t('app.overview.default_models')}</div>
                <ul className="kv-list">
                  <li>
                    <span>{t('app.overview.model_asr')}</span>
                    <code>{boot.models.defaults.asr}</code>
                  </li>
                  <li>
                    <span>{t('app.overview.model_polish')}</span>
                    <code>{boot.models.defaults.polish}</code>
                  </li>
                  <li>
                    <span>{t('app.overview.model_vision')}</span>
                    <code>{boot.models.defaults.vision}</code>
                  </li>
                </ul>
              </div>
              <div className="card" data-testid="card-dictation-preferences">
                <div className="card-label">{t('app.overview.dictation_prefs')}</div>
                <div className="pref-title">{t('app.overview.structure_level')}</div>
                <p className="muted small pref-desc">{t('app.overview.structure_level_desc')}</p>
                <div
                  className="pref-options"
                  role="radiogroup"
                  aria-label={t('app.overview.structure_level')}
                >
                  {(
                    [
                      {
                        value: 'standard' as const,
                        label: t('app.overview.structure_level.standard'),
                        desc: t('app.overview.structure_level.standard_desc'),
                        model: boot.models.defaults.polish,
                      },
                      {
                        value: 'high' as const,
                        label: t('app.overview.structure_level.high'),
                        desc: t('app.overview.structure_level.high_desc'),
                        model: highStructureModel,
                      },
                    ] as const
                  ).map((opt) => {
                    const active = structureLevel === opt.value;
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        data-testid={`structure-level-${opt.value}`}
                        className={`pref-option${active ? ' active' : ''}`}
                        disabled={savingPrefs}
                        onClick={() => void handleStructureLevelChange(opt.value)}
                      >
                        <span className="pref-option-head">
                          <span className="pref-option-label">{opt.label}</span>
                          <code>{opt.model}</code>
                        </span>
                        <span className="muted small">{opt.desc}</span>
                      </button>
                    );
                  })}
                </div>
              </div>
              <div className="card">
                <div className="card-label">{t('app.overview.storage_dir')}</div>
                <code>{boot.storage.user_prefix}/</code>
                <p className="muted small">{t('app.overview.storage_desc')}</p>
              </div>
            </div>
          </section>
        )}

        {tab === 'dictations' && <DictationHistorySection key={boot.user.id} onNotice={setNotice} />}

        {tab === 'personal-words' && (
          <section data-testid="section-personal-words">
            <h2>{t('app.personal_words.title')}</h2>
            <PersonalWords key={boot.user.id} userID={boot.user.id} />
            <HiddenTeamWords />
          </section>
        )}

        {tab === 'items' && (
          <section data-testid="section-items">
            <div className="section-head">
              <h2>{t('app.items.title')}</h2>
              <div className="segmented">
                {(['all', 'mine', 'shared'] as const).map((sc) => (
                  <button key={sc} className={itemScope === sc ? 'active' : ''} onClick={() => setItemScope(sc)}>
                    {t(`app.items.scope.${sc}`)}
                  </button>
                ))}
              </div>
            </div>

            <div className="two-col">
              <div className="card">
                <h3>{t('app.items.projects')}</h3>
                <ul className="project-list">
                  <li className={selectedProject === '' ? 'selected' : ''} onClick={() => setSelectedProject('')}>
                    <span>{t('common_ui.all_projects')}</span>
                  </li>
                  <li className={selectedProject === 'inbox' ? 'selected' : ''} onClick={() => setSelectedProject('inbox')}>
                    <span>{t('app.items.unassigned')}</span>
                  </li>
                  {projects.map((p) => (
                    <li
                      key={p.id}
                      className={selectedProject === p.id ? 'selected' : ''}
                      onClick={() => setSelectedProject(p.id)}
                    >
                      <span>
                        <strong>{p.key}</strong> {p.name}
                        <em className="badge" data-testid="project-visibility" data-visibility={p.visibility}>
                          {visibilityLabel(p.visibility)}
                        </em>
                        {p.permission !== 'owner' && (
                          <em className="badge">{p.permission === 'write' ? t('common_ui.can_edit') : t('common_ui.can_view')}</em>
                        )}
                      </span>
                      {p.permission === 'owner' && (
                        <button
                          className="btn-ghost small"
                          data-testid="project-settings-button"
                          onClick={(e) => {
                            e.stopPropagation();
                            void openShareModal('project', p.id, p.name);
                          }}
                        >
                          {t('app.items.project_settings')}
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
                <form
                  className="inline-form"
                  onSubmit={async (e) => {
                    e.preventDefault();
                    if (!newProjName.trim()) return;
                    await api.createProject(newProjName.trim(), '', '', newProjVisibility);
                    setNewProjName('');
                    await refreshItems();
                  }}
                >
                  <input
                    data-testid="new-project-name"
                    placeholder={t('app.items.new_project_placeholder')}
                    value={newProjName}
                    onChange={(e) => setNewProjName(e.target.value)}
                  />
                  <select
                    value={newProjVisibility}
                    onChange={(e) => setNewProjVisibility(e.target.value as ProjectVisibility)}
                  >
                    {VISIBILITY_VALUES.map((v) => (
                      <option key={v} value={v}>
                        {visibilityLabel(v)}
                      </option>
                    ))}
                  </select>
                  <button className="btn-secondary" data-testid="create-project-submit" type="submit">
                    {t('app.items.create_project')}
                  </button>
                </form>
              </div>

              <div className="stack-col">
                <div className="card">
                  <h3>{t('app.items.list_title')}</h3>
                  <form
                    className="stack-form"
                    onSubmit={async (e) => {
                      e.preventDefault();
                      if (!newItemTitle.trim()) return;
                      await api.createItem({
                        project_id: selectedProject && selectedProject !== 'inbox' ? selectedProject : undefined,
                        title: newItemTitle.trim(),
                        kind: 'task',
                        body_md: newItemBody.trim(),
                      });
                      setNewItemTitle('');
                      setNewItemBody('');
                      await refreshItems();
                    }}
                  >
                    <input
                      data-testid="new-item-title"
                      placeholder={t('app.items.new_item_title')}
                      value={newItemTitle}
                      onChange={(e) => setNewItemTitle(e.target.value)}
                    />
                    <div className="inline-form">
                      <input
                        data-testid="new-item-body"
                        placeholder={t('app.items.new_item_body')}
                        value={newItemBody}
                        onChange={(e) => setNewItemBody(e.target.value)}
                      />
                      <button className="btn-primary" data-testid="create-item-submit" type="submit">
                        {t('app.items.create_item')}
                      </button>
                    </div>
                  </form>

                  {selectedItemIds.size > 0 && (() => {
                    const selectedRows = items.filter((it) => selectedItemIds.has(it.id));
                    const shareable = selectedRows.filter(canProjectSharePortalItem);
                    const toShare = shareable.filter((it) => !it.project_shared);
                    const toUnshare = shareable.filter((it) => !!it.project_shared);
                    return (
                      <div className="selection-bar" data-testid="items-selection-bar">
                        <span>{t('app.items.selected_count', { count: selectedRows.length })}</span>
                        {toShare.length > 0 && (
                          <button
                            className="btn-secondary small"
                            data-testid="batch-project-share"
                            onClick={() => void applyProjectShare(toShare, true)}
                          >
                            {t('app.items.share_in_project')}
                            {selectedRows.length > 1 && toShare.length < selectedRows.length ? ` (${toShare.length})` : ''}
                          </button>
                        )}
                        {toUnshare.length > 0 && (
                          <button
                            className="btn-ghost small"
                            data-testid="batch-project-unshare"
                            onClick={() => void applyProjectShare(toUnshare, false)}
                          >
                            {t('app.items.unshare_in_project')}
                            {selectedRows.length > 1 && toUnshare.length < selectedRows.length ? ` (${toUnshare.length})` : ''}
                          </button>
                        )}
                        <button
                          className="btn-ghost small"
                          onClick={() => {
                            setSelectedItemIds(new Set());
                            setLastSelectedIdx(null);
                          }}
                        >
                          {t('app.items.clear_selection')}
                        </button>
                      </div>
                    );
                  })()}

                  <ul className="item-list">
                    {items.map((it, idx) => {
                      const isSelected = selectedItemIds.has(it.id);
                      return (
                      <li
                        key={it.id}
                        className={`item-row ${isSelected ? 'selected' : ''}`}
                        data-testid="portal-item-row"
                        onClick={(e) => {
                          if ((e.target as HTMLElement).closest('button, input')) return;
                          if (e.shiftKey || e.ctrlKey || e.metaKey) {
                            toggleItemSelection(idx, it, { shift: e.shiftKey, toggle: e.ctrlKey || e.metaKey });
                          }
                        }}
                        onContextMenu={(e) => {
                          const targets = isSelected ? items.filter((row) => selectedItemIds.has(row.id)) : [it];
                          const shareable = targets.filter(canProjectSharePortalItem);
                          if (shareable.length === 0) return;
                          e.preventDefault();
                          if (!isSelected) {
                            setSelectedItemIds(new Set([it.id]));
                            setLastSelectedIdx(idx);
                          }
                          setItemMenu({ x: e.clientX, y: e.clientY, targets });
                        }}
                      >
                        <div className="item-row-lead">
                          <input
                            type="checkbox"
                            checked={isSelected}
                            aria-label={t('app.items.select_item', { title: it.title })}
                            onChange={(e) =>
                              toggleItemSelection(idx, it, {
                                shift: (e.nativeEvent as MouseEvent).shiftKey,
                                toggle: true,
                              })
                            }
                          />
                          <div>
                            <div className="item-title">
                              <code>{it.item_code}</code> {it.title}
                              <span className="badge">{it.state}</span>
                              {it.project_id && it.permission === 'owner' && (
                                <span
                                  className="badge"
                                  data-testid="item-project-share-state"
                                  data-project-shared={it.project_shared ? 'true' : 'false'}
                                >
                                  {it.project_shared ? t('app.items.project_shared') : t('app.items.private_only')}
                                </span>
                              )}
                              {it.permission !== 'owner' && (
                                <span className="badge">{it.permission === 'write' ? t('common_ui.can_edit') : t('common_ui.can_view')}</span>
                              )}
                            </div>
                            {it.body_md && <div className="muted small">{it.body_md}</div>}
                          </div>
                        </div>
                        <div className="row-actions">
                          {it.permission !== 'read' && it.state !== 'done' && (
                            <button
                              className="btn-secondary small"
                              onClick={async () => {
                                await api.updateItem(it.id, { state: 'done', expected_version: it.version });
                                await refreshItems();
                              }}
                            >
                              {t('app.items.mark_done')}
                            </button>
                          )}
                          {it.permission === 'owner' && (
                            <button
                              className="btn-ghost small"
                              onClick={() => void openShareModal('item', it.id, it.title)}
                            >
                              {t('app.items.share')}
                            </button>
                          )}
                        </div>
                      </li>
                      );
                    })}
                    {items.length === 0 && <li className="muted">{t('app.items.empty')}</li>}
                  </ul>
                  {itemMenu && (() => {
                    const shareable = itemMenu.targets.filter(canProjectSharePortalItem);
                    const toShare = shareable.filter((it) => !it.project_shared);
                    const toUnshare = shareable.filter((it) => !!it.project_shared);
                    const n = itemMenu.targets.length;
                    return (
                      <div
                        className="item-context-menu"
                        role="menu"
                        data-testid="item-context-menu"
                        style={{ left: itemMenu.x, top: itemMenu.y }}
                        onClick={(e) => e.stopPropagation()}
                      >
                        {toShare.length > 0 && (
                          <button
                            type="button"
                            role="menuitem"
                            data-testid="menu-project-share"
                            onClick={() => void applyProjectShare(toShare, true)}
                          >
                            {t('app.items.share_in_project')}
                            {n > 1 && toShare.length < n ? ` (${toShare.length})` : ''}
                          </button>
                        )}
                        {toUnshare.length > 0 && (
                          <button
                            type="button"
                            role="menuitem"
                            data-testid="menu-project-unshare"
                            onClick={() => void applyProjectShare(toUnshare, false)}
                          >
                            {t('app.items.unshare_in_project')}
                            {n > 1 && toUnshare.length < n ? ` (${toUnshare.length})` : ''}
                          </button>
                        )}
                      </div>
                    );
                  })()}
                </div>

                {activeProject && <ProjectNotesCard project={activeProject} currentUserId={boot.user.id} />}
              </div>
            </div>

            {shareTarget && (
              <div className="modal-backdrop" onClick={() => setShareTarget(null)}>
                <div className="modal" data-testid="share-modal" onClick={(e) => e.stopPropagation()}>
                  <h3>{shareTarget.kind === 'project' ? shareTarget.title : t('app.share.item_title', { title: shareTarget.title })}</h3>
                  {settingsProject && <ProjectVisibilityPicker project={settingsProject} onChanged={refreshItems} />}
                  {settingsProject && <ProjectDailyReportSwitch project={settingsProject} onChanged={refreshItems} />}
                  {settingsProject && <ProjectOverviewSwitch project={settingsProject} onChanged={refreshItems} />}
                  {showMembers && settingsProject && <div className="card-label">{t('app.share.members')}</div>}
                  {showMembers && (
                  <div className="inline-form">
                    <select data-testid="share-member-select" value={shareUserId} onChange={(e) => setShareUserId(e.target.value)}>
                      <option value="">{t('app.share.select_member')}</option>
                      {members
                        .filter((m) => m.id !== boot.user.id)
                        .map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.display_name || m.email} ({m.email})
                          </option>
                        ))}
                    </select>
                    <select value={sharePerm} onChange={(e) => setSharePerm(e.target.value as 'read' | 'write')}>
                      <option value="read">{t('common_ui.can_view')}</option>
                      <option value="write">{t('common_ui.can_edit')}</option>
                    </select>
                    <button className="btn-primary" data-testid="share-add-button" onClick={() => void addShare()}>
                      {t('common_ui.add')}
                    </button>
                  </div>
                  )}
                  {showMembers && (
                  <ul className="share-list" data-testid="share-list">
                    {shares.map((s) => (
                      <li key={s.target_user_id}>
                        <span>
                          {s.display_name || s.email} <em className="badge">{s.permission === 'write' ? t('common_ui.can_edit') : t('common_ui.can_view')}</em>
                        </span>
                        <button className="btn-ghost small" onClick={() => void removeShare(s.target_user_id)}>
                          {t('common_ui.remove')}
                        </button>
                      </li>
                    ))}
                    {shares.length === 0 && (
                      <li className="muted small">{settingsProject ? t('app.share.empty_project') : t('app.share.empty_item')}</li>
                    )}
                  </ul>
                  )}
                  <button className="btn-secondary" data-testid="share-modal-close" onClick={() => setShareTarget(null)}>
                    {t('common_ui.close')}
                  </button>
                </div>
              </div>
            )}
          </section>
        )}

        {tab === 'downloads' && <ClientDownloadsSection state={clientRelease} />}

        {tab === 'mcp' && (
          <section data-testid="section-mcp">
            <h2>{t('app.mcp.title')}</h2>
            <div className="card">
              <div className="card-label">{t('app.mcp.endpoint')}</div>
              <code>{mcpEndpoint || boot.mcp.endpoint}</code>
              <form
                className="inline-form mt"
                onSubmit={async (e) => {
                  e.preventDefault();
                  const r = await api.createMCPToken(newTokenName.trim() || 'My Agent');
                  setCreatedToken(r.token);
                  setNewTokenName('');
                  await refreshMCP();
                }}
              >
                <input
                  data-testid="mcp-token-name"
                  placeholder={t('app.mcp.token_name_placeholder')}
                  value={newTokenName}
                  onChange={(e) => setNewTokenName(e.target.value)}
                />
                <button className="btn-primary" data-testid="mcp-create-token" type="submit">
                  {t('app.mcp.create_token')}
                </button>
              </form>
              {createdToken && (
                <div className="token-reveal">
                  <div>{t('app.mcp.token_once_notice')}</div>
                  <code data-testid="mcp-token-reveal">{createdToken}</code>
                </div>
              )}
              <pre className="code-block">
                {buildMCPClientConfig(mcpEndpoint || boot.mcp.endpoint, createdToken || '<YOUR_MCP_TOKEN>')}
              </pre>
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('app.mcp.col.name')}</th>
                    <th>{t('app.mcp.col.prefix')}</th>
                    <th>{t('app.mcp.col.last_used')}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {mcpTokens.map((tok) => (
                    <tr key={tok.id}>
                      <td>{tok.name}</td>
                      <td>
                        <code>{tok.token_prefix}…</code>
                      </td>
                      <td>{tok.last_used_at ? formatDateTime(tok.last_used_at) : t('app.mcp.never_used')}</td>
                      <td>
                        <button
                          className="btn-ghost small"
                          onClick={async () => {
                            await api.revokeMCPToken(tok.id);
                            await refreshMCP();
                          }}
                        >
                          {t('app.mcp.revoke')}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        )}

        {tab === 'admin-users' && isAdmin && (
          <section data-testid="section-admin-users">
            <h2>{t('app.users.title')}</h2>
            <div className="card">
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('app.users.col.member')}</th>
                    <th>{t('app.users.col.role')}</th>
                    <th>{t('app.users.col.status')}</th>
                    <th>{t('app.users.col.tokens')}</th>
                    <th>{t('app.users.col.asr')}</th>
                    <th>{t('app.users.col.actions')}</th>
                  </tr>
                </thead>
                <tbody>
                  {adminUsers.map((u) => (
                    <tr key={u.id}>
                      <td>
                        <div>{u.display_name || '—'}</div>
                        <div className="muted small">{u.email}</div>
                      </td>
                      <td>{u.role}</td>
                      <td>{u.status}</td>
                      <td>
                        {i18n().formatNumber(u.token_used)} / {i18n().formatNumber(u.token_limit)}
                      </td>
                      <td>
                        {i18n().formatNumber(u.asr_seconds_used)} / {i18n().formatNumber(u.asr_seconds_limit)}
                      </td>
                      <td className="row-actions">
                        <button
                          className="btn-secondary small"
                          onClick={async () => {
                            const nextRole = u.role === 'admin' ? 'member' : 'admin';
                            await api.adminUpdateUser(u.id, { role: nextRole });
                            setAdminUsers((await api.adminListUsers()).users);
                          }}
                        >
                          {u.role === 'admin' ? t('app.users.make_member') : t('app.users.make_admin')}
                        </button>
                        <button
                          className="btn-secondary small"
                          onClick={async () => {
                            await api.adminUpdateUser(u.id, { token_limit: u.token_limit + 50_000_000 });
                            setAdminUsers((await api.adminListUsers()).users);
                            setNotice(t('app.users.quota_added', { email: u.email }));
                          }}
                        >
                          {t('app.users.add_quota')}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        )}

        {tab === 'admin-provider' && isAdmin && providerCfg && (
          <section data-testid="section-admin-provider">
            <h2>{t('app.provider.title')}</h2>
            <form
              className="card stack-form"
              onSubmit={async (e) => {
                e.preventDefault();
                const res = await api.adminUpdateProvider({
                  base_url: providerCfg.base_url,
                  api_key: providerKeyInput.trim() || undefined,
                  default_asr: providerCfg.default_asr,
                  default_text: providerCfg.default_text,
                  default_structure_high: providerCfg.default_structure_high,
                  default_vision: providerCfg.default_vision,
                });
                setProviderCfg(res.provider);
                setBoot((prev) =>
                  prev
                    ? {
                        ...prev,
                        models: {
                          ...prev.models,
                          defaults: {
                            ...prev.models.defaults,
                            asr: res.provider.default_asr,
                            polish: res.provider.default_text,
                            structure_high: res.provider.default_structure_high,
                            translate: res.provider.default_text,
                            vision: res.provider.default_vision,
                          },
                        },
                      }
                    : prev,
                );
                setProviderKeyInput('');
                setNotice(t('app.provider.saved'));
              }}
            >
              <label>
                <span>DashScope Base URL</span>
                <input
                  value={providerCfg.base_url}
                  onChange={(e) => setProviderCfg({ ...providerCfg, base_url: e.target.value })}
                />
              </label>
              <label>
                <span>{providerCfg.has_api_key ? t('app.provider.api_key_set') : t('app.provider.api_key_unset')}</span>
                <input
                  type="password"
                  placeholder="sk-..."
                  value={providerKeyInput}
                  onChange={(e) => setProviderKeyInput(e.target.value)}
                />
              </label>
              <label>
                <span>{t('app.provider.default_asr')}</span>
                <input
                  value={providerCfg.default_asr}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_asr: e.target.value })}
                />
              </label>
              <label>
                <span>{t('app.provider.default_text')}</span>
                <input
                  value={providerCfg.default_text}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_text: e.target.value })}
                />
              </label>
              <label>
                <span>{t('app.provider.default_structure_high')}</span>
                <input
                  data-testid="provider-default-structure-high"
                  value={providerCfg.default_structure_high}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_structure_high: e.target.value })}
                />
              </label>
              <label>
                <span>{t('app.provider.default_vision')}</span>
                <input
                  value={providerCfg.default_vision}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_vision: e.target.value })}
                />
              </label>
              <button className="btn-primary" type="submit">
                {t('app.provider.save')}
              </button>
            </form>
          </section>
        )}

        {tab === 'reports' && <DailyReportsSection projects={projects} members={members} />}

        {tab === 'admin-projects' && isAdmin && <AdminProjectsSection members={members} onNotice={setNotice} />}

        {tab === 'admin-assets' && isAdmin && <AdminAssetsSection members={members} projects={adminProjects} />}

        {tab === 'admin-vocab' && isAdmin && <AdminVocabSection onNotice={setNotice} />}
      </main>
    </div>
  );
}
