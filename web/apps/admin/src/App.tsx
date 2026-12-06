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
import { ProjectNotesCard } from './ProjectNotesCard';
import { liveSelection } from './projectSelection';
import {
  ProjectDailyReportSwitch,
  ProjectOverviewSwitch,
  ProjectVisibilityPicker,
  VISIBILITY_OPTIONS,
  visibilityLabel,
} from './ProjectVisibility';

type Tab =
  | 'overview'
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

  async function refreshItems() {
    const [pr, ir, mr] = await Promise.all([
      api.listProjects(),
      api.listItems({ scope: itemScope, project_id: selectedProject || undefined }),
      api.teamMembers(),
    ]);
    setProjects(pr.projects);
    setItems(ir.items);
    setMembers(mr.members);
    // The selected project was deleted (or is no longer visible): show Unassigned.
    const next = liveSelection(selectedProject, pr.projects, 'inbox');
    if (next !== selectedProject) setSelectedProject(next);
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

  if (loading) {
    return <div className="center-shell">正在加载…</div>;
  }

  if (sessionUnavailable) {
    return (
      <div className="center-shell">
        <div className="login-card">
          <p role="alert">暂时无法打开团队空间。</p>
          <button className="btn-secondary" onClick={() => void loadSession()}>重试</button>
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
          <p className="muted">登录团队账号以管理待办、额度与 MCP 凭证。</p>
          {error && <div className="alert-error">{error}</div>}
          {providers?.oidc_enabled && (
            <a className="btn-primary full" href="/auth/login?return_to=/">
              使用 EAT 账号登录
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
              <div className="divider">开发登录</div>
              <input
                type="email"
                required
                placeholder="邮箱"
                value={devEmail}
                onChange={(e) => setDevEmail(e.target.value)}
              />
              <input
                type="text"
                placeholder="姓名（可选）"
                value={devName}
                onChange={(e) => setDevName(e.target.value)}
              />
              <button className="btn-secondary full" type="submit">
                登录
              </button>
            </form>
          )}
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
          <button className={tab === 'overview' ? 'active' : ''} onClick={() => setTab('overview')}>
            概览与额度
          </button>
          <button className={tab === 'personal-words' ? 'active' : ''} onClick={() => setTab('personal-words')}>
            个人词库
          </button>
          <button className={tab === 'items' ? 'active' : ''} onClick={() => setTab('items')}>
            项目与事项
          </button>
          <button className={tab === 'reports' ? 'active' : ''} onClick={() => setTab('reports')}>
            日报与全景
          </button>
          <button className={tab === 'mcp' ? 'active' : ''} onClick={() => setTab('mcp')}>
            MCP 访问
          </button>
          <button
            className={`nav-item-row ${tab === 'downloads' ? 'active' : ''}`}
            onClick={() => setTab('downloads')}
          >
            <span>客户端下载</span>
            {clientRelease.release?.version && (
              <span className="nav-version-badge">{formatVersionLabel(clientRelease.release.version)}</span>
            )}
          </button>
          {isAdmin && (
            <>
              <div className="nav-section">管理后台</div>
              <button className={tab === 'admin-projects' ? 'active' : ''} onClick={() => setTab('admin-projects')}>
                全部项目
              </button>
              <button className={tab === 'admin-users' ? 'active' : ''} onClick={() => setTab('admin-users')}>
                成员与额度
              </button>
              <button className={tab === 'admin-provider' ? 'active' : ''} onClick={() => setTab('admin-provider')}>
                百炼模型配置
              </button>
              <button className={tab === 'admin-assets' ? 'active' : ''} onClick={() => setTab('admin-assets')}>
                用量与语音记录
              </button>
              <button className={tab === 'admin-vocab' ? 'active' : ''} onClick={() => setTab('admin-vocab')}>
                团队词库
              </button>
            </>
          )}
        </nav>
        <div className="sidebar-footer">
          <div className="user-name">{boot.user.display_name || boot.user.email}</div>
          <div className="muted small">{isAdmin ? '管理员' : '成员'}</div>
          <button
            className="btn-ghost small"
            onClick={async () => {
              await api.logout();
              setBoot(null);
            }}
          >
            退出登录
          </button>
        </div>
      </aside>

      <main className="content">
        {notice && (
          <div className="notice" onClick={() => setNotice('')}>
            {notice}
          </div>
        )}

        {tab === 'overview' && (
          <section>
            <h2>概览与额度</h2>
            <div className="cards-grid">
              <div className="card">
                <div className="card-label">文本 / 视觉额度（Tokens）</div>
                <div className="card-metric">
                  {boot.quota.token_used.toLocaleString()} / {boot.quota.token_limit.toLocaleString()}
                </div>
                <div className="bar">
                  <div
                    className="bar-fill"
                    style={{ width: `${formatQuotaPercent(boot.quota.token_used, boot.quota.token_limit)}%` }}
                  />
                </div>
              </div>
              <div className="card">
                <div className="card-label">语音识别额度（秒）</div>
                <div className="card-metric">
                  {boot.quota.asr_seconds_used.toLocaleString()} / {boot.quota.asr_seconds_limit.toLocaleString()}
                </div>
                <div className="bar">
                  <div
                    className="bar-fill"
                    style={{ width: `${formatQuotaPercent(boot.quota.asr_seconds_used, boot.quota.asr_seconds_limit)}%` }}
                  />
                </div>
              </div>
              <div className="card">
                <div className="card-label">默认模型（百炼托管）</div>
                <ul className="kv-list">
                  <li>
                    <span>语音识别</span>
                    <code>{boot.models.defaults.asr}</code>
                  </li>
                  <li>
                    <span>润色与翻译</span>
                    <code>{boot.models.defaults.polish}</code>
                  </li>
                  <li>
                    <span>视觉理解</span>
                    <code>{boot.models.defaults.vision}</code>
                  </li>
                </ul>
              </div>
              <div className="card">
                <div className="card-label">云端存储目录</div>
                <code>{boot.storage.user_prefix}/</code>
                <p className="muted small">录音、截图与备忘录通过直链上传至阿里云 OSS，语音文本将归档至企业资产库。</p>
              </div>
            </div>
          </section>
        )}

        {tab === 'personal-words' && (
          <section>
            <h2>个人词库</h2>
            <PersonalWords key={boot.user.id} userID={boot.user.id} />
            <HiddenTeamWords />
          </section>
        )}

        {tab === 'items' && (
          <section>
            <div className="section-head">
              <h2>项目与待办</h2>
              <div className="segmented">
                {(['all', 'mine', 'shared'] as const).map((sc) => (
                  <button key={sc} className={itemScope === sc ? 'active' : ''} onClick={() => setItemScope(sc)}>
                    {sc === 'all' ? '全部' : sc === 'mine' ? '我的' : '共享给我'}
                  </button>
                ))}
              </div>
            </div>

            <div className="two-col">
              <div className="card">
                <h3>项目</h3>
                <ul className="project-list">
                  <li className={selectedProject === '' ? 'selected' : ''} onClick={() => setSelectedProject('')}>
                    <span>全部项目</span>
                  </li>
                  <li className={selectedProject === 'inbox' ? 'selected' : ''} onClick={() => setSelectedProject('inbox')}>
                    <span>待处理</span>
                  </li>
                  {projects.map((p) => (
                    <li
                      key={p.id}
                      className={selectedProject === p.id ? 'selected' : ''}
                      onClick={() => setSelectedProject(p.id)}
                    >
                      <span>
                        <strong>{p.key}</strong> {p.name}
                        <em className="badge">{visibilityLabel(p.visibility)}</em>
                        {p.permission !== 'owner' && (
                          <em className="badge">{p.permission === 'write' ? '可编辑' : '可查看'}</em>
                        )}
                      </span>
                      {p.permission === 'owner' && (
                        <button
                          className="btn-ghost small"
                          onClick={(e) => {
                            e.stopPropagation();
                            void openShareModal('project', p.id, p.name);
                          }}
                        >
                          设置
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
                    placeholder="新建项目名称"
                    value={newProjName}
                    onChange={(e) => setNewProjName(e.target.value)}
                  />
                  <select
                    value={newProjVisibility}
                    onChange={(e) => setNewProjVisibility(e.target.value as ProjectVisibility)}
                  >
                    {VISIBILITY_OPTIONS.map((o) => (
                      <option key={o.value} value={o.value}>
                        {o.label}
                      </option>
                    ))}
                  </select>
                  <button className="btn-secondary" type="submit">
                    新建
                  </button>
                </form>
              </div>

              <div className="stack-col">
                <div className="card">
                  <h3>待办事项</h3>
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
                      placeholder="添加待办标题…"
                      value={newItemTitle}
                      onChange={(e) => setNewItemTitle(e.target.value)}
                    />
                    <div className="inline-form">
                      <input
                        placeholder="补充说明（可选）"
                        value={newItemBody}
                        onChange={(e) => setNewItemBody(e.target.value)}
                      />
                      <button className="btn-primary" type="submit">
                        创建
                      </button>
                    </div>
                  </form>

                  <ul className="item-list">
                    {items.map((it) => (
                      <li key={it.id} className="item-row">
                        <div>
                          <div className="item-title">
                            <code>{it.item_code}</code> {it.title}
                            <span className="badge">{it.state}</span>
                            {it.permission !== 'owner' && (
                              <span className="badge">{it.permission === 'write' ? '可编辑' : '可查看'}</span>
                            )}
                          </div>
                          {it.body_md && <div className="muted small">{it.body_md}</div>}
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
                              标记完成
                            </button>
                          )}
                          {it.permission === 'owner' && (
                            <button
                              className="btn-ghost small"
                              onClick={() => void openShareModal('item', it.id, it.title)}
                            >
                              共享
                            </button>
                          )}
                        </div>
                      </li>
                    ))}
                    {items.length === 0 && <li className="muted">暂无事项</li>}
                  </ul>
                </div>

                {activeProject && <ProjectNotesCard project={activeProject} currentUserId={boot.user.id} />}
              </div>
            </div>

            {shareTarget && (
              <div className="modal-backdrop" onClick={() => setShareTarget(null)}>
                <div className="modal" onClick={(e) => e.stopPropagation()}>
                  <h3>{shareTarget.kind === 'project' ? shareTarget.title : `共享：${shareTarget.title}`}</h3>
                  {settingsProject && <ProjectVisibilityPicker project={settingsProject} onChanged={refreshItems} />}
                  {settingsProject && <ProjectDailyReportSwitch project={settingsProject} onChanged={refreshItems} />}
                  {settingsProject && <ProjectOverviewSwitch project={settingsProject} onChanged={refreshItems} />}
                  {showMembers && settingsProject && <div className="card-label">成员</div>}
                  {showMembers && (
                  <div className="inline-form">
                    <select value={shareUserId} onChange={(e) => setShareUserId(e.target.value)}>
                      <option value="">选择成员…</option>
                      {members
                        .filter((m) => m.id !== boot.user.id)
                        .map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.display_name || m.email} ({m.email})
                          </option>
                        ))}
                    </select>
                    <select value={sharePerm} onChange={(e) => setSharePerm(e.target.value as 'read' | 'write')}>
                      <option value="read">可查看</option>
                      <option value="write">可编辑</option>
                    </select>
                    <button className="btn-primary" onClick={() => void addShare()}>
                      添加
                    </button>
                  </div>
                  )}
                  {showMembers && (
                  <ul className="share-list">
                    {shares.map((s) => (
                      <li key={s.target_user_id}>
                        <span>
                          {s.display_name || s.email} <em className="badge">{s.permission === 'write' ? '可编辑' : '可查看'}</em>
                        </span>
                        <button className="btn-ghost small" onClick={() => void removeShare(s.target_user_id)}>
                          移除
                        </button>
                      </li>
                    ))}
                    {shares.length === 0 && (
                      <li className="muted small">{settingsProject ? '还没有邀请成员。' : '还没有共享给其他人。'}</li>
                    )}
                  </ul>
                  )}
                  <button className="btn-secondary" onClick={() => setShareTarget(null)}>
                    关闭
                  </button>
                </div>
              </div>
            )}
          </section>
        )}

        {tab === 'downloads' && <ClientDownloadsSection state={clientRelease} />}

        {tab === 'mcp' && (
          <section>
            <h2>Streamable HTTP MCP 接入</h2>
            <div className="card">
              <div className="card-label">接入地址</div>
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
                  placeholder="令牌名称（例如 Claude Code）"
                  value={newTokenName}
                  onChange={(e) => setNewTokenName(e.target.value)}
                />
                <button className="btn-primary" type="submit">
                  生成个人令牌
                </button>
              </form>
              {createdToken && (
                <div className="token-reveal">
                  <div>新令牌仅展示一次，请妥善保存：</div>
                  <code>{createdToken}</code>
                </div>
              )}
              <pre className="code-block">
                {buildMCPClientConfig(mcpEndpoint || boot.mcp.endpoint, createdToken || '<YOUR_MCP_TOKEN>')}
              </pre>
              <table className="table">
                <thead>
                  <tr>
                    <th>名称</th>
                    <th>前缀</th>
                    <th>最近使用</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {mcpTokens.map((t) => (
                    <tr key={t.id}>
                      <td>{t.name}</td>
                      <td>
                        <code>{t.token_prefix}…</code>
                      </td>
                      <td>{t.last_used_at ? new Date(t.last_used_at).toLocaleString() : '未使用'}</td>
                      <td>
                        <button
                          className="btn-ghost small"
                          onClick={async () => {
                            await api.revokeMCPToken(t.id);
                            await refreshMCP();
                          }}
                        >
                          吊销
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
          <section>
            <h2>成员与额度管理</h2>
            <div className="card">
              <table className="table">
                <thead>
                  <tr>
                    <th>成员</th>
                    <th>角色</th>
                    <th>状态</th>
                    <th>Token 用量 / 上限</th>
                    <th>语音秒数 / 上限</th>
                    <th>操作</th>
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
                        {u.token_used.toLocaleString()} / {u.token_limit.toLocaleString()}
                      </td>
                      <td>
                        {u.asr_seconds_used.toLocaleString()} / {u.asr_seconds_limit.toLocaleString()}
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
                          设为{u.role === 'admin' ? '成员' : '管理员'}
                        </button>
                        <button
                          className="btn-secondary small"
                          onClick={async () => {
                            await api.adminUpdateUser(u.id, { token_limit: u.token_limit + 50_000_000 });
                            setAdminUsers((await api.adminListUsers()).users);
                            setNotice(`已为 ${u.email} 增加 50M Token 额度`);
                          }}
                        >
                          +50M 额度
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
          <section>
            <h2>阿里云百炼配置</h2>
            <form
              className="card stack-form"
              onSubmit={async (e) => {
                e.preventDefault();
                const res = await api.adminUpdateProvider({
                  base_url: providerCfg.base_url,
                  api_key: providerKeyInput.trim() || undefined,
                  default_asr: providerCfg.default_asr,
                  default_text: providerCfg.default_text,
                  default_vision: providerCfg.default_vision,
                });
                setProviderCfg(res.provider);
                setProviderKeyInput('');
                setNotice('百炼配置已保存');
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
                <span>DashScope API Key（{providerCfg.has_api_key ? '已配置，留空保持不变' : '未配置'}）</span>
                <input
                  type="password"
                  placeholder="sk-..."
                  value={providerKeyInput}
                  onChange={(e) => setProviderKeyInput(e.target.value)}
                />
              </label>
              <label>
                <span>默认语音识别模型（ASR）</span>
                <input
                  value={providerCfg.default_asr}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_asr: e.target.value })}
                />
              </label>
              <label>
                <span>默认文本润色 / 翻译模型</span>
                <input
                  value={providerCfg.default_text}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_text: e.target.value })}
                />
              </label>
              <label>
                <span>默认视觉模型</span>
                <input
                  value={providerCfg.default_vision}
                  onChange={(e) => setProviderCfg({ ...providerCfg, default_vision: e.target.value })}
                />
              </label>
              <button className="btn-primary" type="submit">
                保存配置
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
