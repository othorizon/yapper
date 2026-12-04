import { describe, expect, it } from 'vitest';
import { buildMCPClientConfig, buildQueryString, formatQuotaPercent } from './api';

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
