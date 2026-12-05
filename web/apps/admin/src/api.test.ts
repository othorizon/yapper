import { afterEach, describe, expect, it, vi } from 'vitest';
import { api, buildMCPClientConfig, buildQueryString, confirmRequiredCount, formatQuotaPercent } from './api';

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
