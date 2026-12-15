import { afterEach, describe, expect, it, vi } from 'vitest';
import { api, buildMCPClientConfig, buildQueryString, confirmRequiredCount, formatQuotaPercent } from './api';
import { canDeleteProjectNote } from './ProjectNotesCard';

describe('admin portal helpers', () => {
  it('formats Streamable HTTP MCP client config', () => {
    const raw = buildMCPClientConfig('https://team.example.com/mcp', 'blt_mcp_123');
    const parsed = JSON.parse(raw);
    expect(parsed.mcpServers.yapper).toEqual({
      type: 'http',
      url: 'https://team.example.com/mcp',
      headers: { Authorization: 'Bearer blt_mcp_123' },
    });
  });

  it('clamps quota percentage safely', () => {
    expect(formatQuotaPercent(0, 0)).toBe(0);
    expect(formatQuotaPercent(25, 100)).toBe(25);
    expect(formatQuotaPercent(150, 100)).toBe(100);
  });

  it('builds query strings omitting blank values', () => {
    expect(buildQueryString({ page: 2, page_size: 50, q: '  OSS  ', user_id: '', job_type: undefined })).toBe(
      '?page=2&page_size=50&q=OSS',
    );
    expect(buildQueryString({ q: '   ' })).toBe('');
  });
});

describe('project visibility calls', () => {
  afterEach(() => vi.unstubAllGlobals());

  function stubFetch(status: number, body: unknown) {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(body), { status }));
    vi.stubGlobal('fetch', fetchMock);
    return fetchMock;
  }

  it('creates a project with the chosen visibility', async () => {
    const fetchMock = stubFetch(201, { project: { id: 'p1', visibility: 'invite_only' } });
    const r = await api.createProject('Roadmap', '', '', 'invite_only');
    expect(r.project.visibility).toBe('invite_only');
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/projects');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ name: 'Roadmap', key: '', description: '', visibility: 'invite_only' });
  });

  it('sends a visibility change, with confirm only when asked', async () => {
    const fetchMock = stubFetch(200, { project: { id: 'p1', visibility: 'public' } });
    await api.updateProject('p1', { visibility: 'public' });
    await api.updateProject('p1', { visibility: 'public', confirm: true });
    const bodies = fetchMock.mock.calls.map((c) => {
      const [url, init] = c as unknown as [string, RequestInit];
      expect(url).toBe('/api/v1/projects/p1');
      expect(init.method).toBe('PATCH');
      return JSON.parse(init.body as string);
    });
    expect(bodies).toEqual([{ visibility: 'public' }, { visibility: 'public', confirm: true }]);
  });

  it('reports how many entries a widening would expose', async () => {
    stubFetch(409, { ok: false, code: 'confirm_required', error: 'confirm required', affected: 7 });
    const err = await api.updateProject('p1', { visibility: 'public' }).catch((e: unknown) => e);
    expect(confirmRequiredCount(err)).toBe(7);
  });

  it('does not mistake other errors for a confirmation', async () => {
    stubFetch(409, { ok: false, code: 'version_conflict', error: 'item version conflict' });
    const err = await api.updateProject('p1', { name: 'x' }).catch((e: unknown) => e);
    expect(confirmRequiredCount(err)).toBeNull();
    expect((err as Error).message).toBe('item version conflict');
    expect(confirmRequiredCount(new Error('boom'))).toBeNull();
  });
});

describe('project notes calls', () => {
  afterEach(() => vi.unstubAllGlobals());

  function stubFetch(status: number, body: unknown) {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(body), { status }));
    vi.stubGlobal('fetch', fetchMock);
    return fetchMock;
  }

  it('lists notes for a project', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      notes: [
        {
          id: 'n1',
          project_id: 'p1',
          author_id: 'u1',
          author_name: 'Alice',
          title: 'ADR',
          content: 'Keep HNSW',
          hindsight_doc_id: 'note_n1',
          can_delete: true,
          created_at: '2026-12-06T00:00:00Z',
          updated_at: '2026-12-06T00:00:00Z',
        },
      ],
    });
    const res = await api.listProjectNotes('p1');
    expect(res.notes).toHaveLength(1);
    expect(res.notes[0].id).toBe('n1');
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit | undefined];
    expect(url).toBe('/api/v1/projects/p1/notes');
    expect(init?.method).toBeUndefined();
  });

  it('deletes a project note', async () => {
    const fetchMock = stubFetch(200, { ok: true });
    const res = await api.deleteProjectNote('p1', 'n1');
    expect(res.ok).toBe(true);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/projects/p1/notes/n1');
    expect(init.method).toBe('DELETE');
  });

  it('shows delete only to the note author or project owner', () => {
    expect(canDeleteProjectNote({ author_id: 'u1', can_delete: true }, { permission: 'read' }, 'u1')).toBe(true);
    expect(canDeleteProjectNote({ author_id: 'u2', can_delete: false }, { permission: 'write' }, 'u1')).toBe(false);
    expect(canDeleteProjectNote({ author_id: 'u2', can_delete: true }, { permission: 'owner' }, 'u1')).toBe(true);
  });
});

describe('project overview calls', () => {
  afterEach(() => vi.unstubAllGlobals());

  function stubFetch(status: number, body: unknown) {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(body), { status }));
    vi.stubGlobal('fetch', fetchMock);
    return fetchMock;
  }

  it('toggles overview_enabled via PATCH /api/v1/projects/{id}', async () => {
    const fetchMock = stubFetch(200, { project: { id: 'p1', overview_enabled: true } });
    const res = await api.updateProject('p1', { overview_enabled: true });
    expect(res.project.overview_enabled).toBe(true);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/projects/p1');
    expect(init.method).toBe('PATCH');
    expect(JSON.parse(init.body as string)).toEqual({ overview_enabled: true });
  });

  it('reads project overview with optional project_id', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      overview: {
        project_id: 'p1',
        projects: [{ project_id: 'p1', project_name: 'Checkout', permission: 'owner', content: 'Ongoing', last_refresh_mode: 'full' }],
      },
    });
    const res = await api.getProjectOverview({ project_id: 'p1' });
    expect(res.overview.projects[0].last_refresh_mode).toBe('full');
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit | undefined];
    expect(url).toBe('/api/v1/reports/overview?project_id=p1');
    expect(init?.method).toBeUndefined();
  });

  it('refreshes project overview via POST /api/v1/reports/overview/refresh', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      overview: { degraded: true, degraded_reason: 'disabled', notice: 'disabled', projects: [] },
    });
    const res = await api.refreshProjectOverview({ project_id: 'p1' });
    expect(res.overview.degraded).toBe(true);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/reports/overview/refresh');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ project_id: 'p1' });
  });
});

describe('admin console calls', () => {
  afterEach(() => vi.unstubAllGlobals());

  function stubFetch(status: number, body: unknown) {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(body), { status }));
    vi.stubGlobal('fetch', fetchMock);
    return fetchMock;
  }

  it('lists all projects via GET /api/v1/admin/projects', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      projects: [{ id: 'p1', name: 'Private Vault', visibility: 'private', permission: 'admin' }],
    });
    const res = await api.adminListProjects();
    expect(res.projects).toHaveLength(1);
    expect(res.projects[0].visibility).toBe('private');
    const [url] = fetchMock.mock.calls[0] as unknown as [string];
    expect(url).toBe('/api/v1/admin/projects');
  });

  it('lists project notes via GET /api/v1/admin/projects/{id}/notes', async () => {
    const fetchMock = stubFetch(200, { ok: true, notes: [{ id: 'n1', title: 'Vault ADR', can_delete: false }] });
    const res = await api.adminListProjectNotes('p1');
    expect(res.notes[0].can_delete).toBe(false);
    const [url] = fetchMock.mock.calls[0] as unknown as [string];
    expect(url).toBe('/api/v1/admin/projects/p1/notes');
  });

  it('reads and refreshes admin daily reports (single and all enabled)', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      report: { start_date: '2026-12-06', end_date: '2026-12-06', timezone: 'Asia/Shanghai', projects: [] },
    });
    await api.adminGetDailyReport({ start_date: '2026-12-06', end_date: '2026-12-06', project_id: 'p1' });
    await api.adminRefreshDailyReport({ date: '2026-12-06', project_id: 'p1' });
    await api.adminRefreshDailyReport({ date: '2026-12-06' });
    const calls = fetchMock.mock.calls as unknown as [string, RequestInit][];
    expect(calls[0][0]).toBe('/api/v1/admin/reports/daily?start_date=2026-12-06&end_date=2026-12-06&project_id=p1');
    expect(calls[1][0]).toBe('/api/v1/admin/reports/daily/refresh');
    expect(calls[1][1].method).toBe('POST');
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ date: '2026-12-06', project_id: 'p1' });
    expect(JSON.parse(calls[2][1].body as string)).toEqual({ date: '2026-12-06' });
  });

  it('reads and refreshes admin overviews (single and all enabled)', async () => {
    const fetchMock = stubFetch(200, { ok: true, overview: { projects: [] } });
    await api.adminGetProjectOverview({ project_id: 'p1' });
    await api.adminRefreshProjectOverview({ project_id: 'p1' });
    await api.adminRefreshProjectOverview({});
    const calls = fetchMock.mock.calls as unknown as [string, RequestInit][];
    expect(calls[0][0]).toBe('/api/v1/admin/reports/overview?project_id=p1');
    expect(calls[1][0]).toBe('/api/v1/admin/reports/overview/refresh');
    expect(calls[1][1].method).toBe('POST');
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ project_id: 'p1' });
    expect(JSON.parse(calls[2][1].body as string)).toEqual({});
  });

  it('filters admin voice assets by project_id and requests audio download URL', async () => {
    const fetchMock = stubFetch(200, { ok: true, assets: [], total: 0, page: 1, page_size: 20 });
    await api.adminVoiceAssets({ project_id: 'unassigned', page: 1, page_size: 20 });
    await api.adminVoiceAssetAudioURL('take-1');
    const calls = fetchMock.mock.calls as unknown as [string][];
    expect(calls[0][0]).toBe('/api/v1/admin/assets/voice?project_id=unassigned&page=1&page_size=20');
    expect(calls[1][0]).toBe('/api/v1/admin/assets/voice/take-1/audio-url');
  });

  it('fetches latest stable releases via GET /api/v1/releases/latest?channel=stable', async () => {
    const fetchMock = stubFetch(200, { channel: 'stable', platforms: {} });
    const res = await api.latestReleases();
    expect(res).toEqual({ channel: 'stable', platforms: {} });
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/releases/latest?channel=stable');
    expect(init.credentials).toBe('include');
  });

  it('reads and updates member dictation preferences', async () => {
    const fetchMock = stubFetch(200, { ok: true, preferences: { structure_level: 'high' } });
    const getRes = await api.getPreferences();
    expect(getRes.preferences.structure_level).toBe('high');
    const patchRes = await api.updatePreferences({ structure_level: 'standard' });
    expect(patchRes.preferences.structure_level).toBe('high');
    const calls = fetchMock.mock.calls as unknown as [string, RequestInit][];
    expect(calls[0][0]).toBe('/api/v1/me/preferences');
    expect(calls[0][1].method).toBeUndefined();
    expect(calls[1][0]).toBe('/api/v1/me/preferences');
    expect(calls[1][1].method).toBe('PATCH');
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ structure_level: 'standard' });
  });

  it('sends default_structure_high when updating admin provider settings', async () => {
    const fetchMock = stubFetch(200, {
      ok: true,
      provider: {
        provider: 'dashscope',
        base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
        has_api_key: true,
        default_asr: 'qwen3-asr-flash',
        default_text: 'deepseek-v4.1-flash',
        default_structure_high: 'qwen3.8-max',
        default_vision: 'qwen3.6-flash',
        models: [],
      },
    });
    const res = await api.adminUpdateProvider({
      base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
      default_asr: 'qwen3-asr-flash',
      default_text: 'deepseek-v4.1-flash',
      default_structure_high: 'qwen3.8-max',
      default_vision: 'qwen3.6-flash',
    });
    expect(res.provider.default_structure_high).toBe('qwen3.8-max');
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/admin/provider');
    expect(init.method).toBe('PUT');
    expect(JSON.parse(init.body as string).default_structure_high).toBe('qwen3.8-max');
  });
});
