import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  clearReleaseCache,
  detectClientPlatform,
  fetchLatestClientRelease,
  formatBytes,
  formatReleaseDate,
  formatVersionLabel,
  parseLatestReleases,
  parseReleaseNotes,
} from './releases';

describe('client release helpers', () => {
  afterEach(() => {
    clearReleaseCache();
    vi.unstubAllGlobals();
  });

  it('prefers macOS universal DMG over arm64 and maps Windows NSIS + MSI with metadata', () => {
    const release = parseLatestReleases({
      channel: 'stable',
      platforms: {
        macos: {
          version: '1.3.0',
          build: '202612061200',
          published_at: '2026-12-06T12:00:00Z',
          notes: 'Fix dictation startup.\n- Faster sync',
          artifacts: [
            {
              arch: 'arm64',
              kind: 'dmg',
              file: 'Yapper-1.3.0-202612061200-arm64.dmg',
              size: 20_000_000,
              sha256: 'aaa111',
              download_url: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-arm64.dmg',
            },
            {
              arch: 'universal',
              kind: 'dmg',
              file: 'Yapper-1.3.0-202612061200-universal.dmg',
              size: 44_669_337,
              sha256: 'bbb222',
              download_url: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg',
            },
          ],
        },
        windows: {
          version: '1.3.0',
          build: '202612061200',
          published_at: '2026-12-06T12:00:00Z',
          notes: 'Fix dictation startup.\n- Faster sync',
          artifacts: [
            {
              arch: 'x86_64',
              kind: 'nsis',
              file: 'Yapper_1.3.0_x64-setup.exe',
              size: 29_779_558,
              sha256: 'ccc333',
              download_url: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe',
            },
            {
              arch: 'x86_64',
              kind: 'msi',
              file: 'Yapper_1.3.0_x64_en-US.msi',
              size: 32_715_571,
              sha256: 'ddd444',
              download_url: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64_en-US.msi',
            },
          ],
        },
      },
    });

    expect(release).not.toBeNull();
    expect(release?.channel).toBe('stable');
    expect(release?.version).toBe('1.3.0');
    expect(release?.build).toBe('202612061200');
    expect(release?.publishedAt).toBe('2026-12-06T12:00:00Z');
    expect(release?.notes).toBe('Fix dictation startup.\n- Faster sync');
    expect(release?.macos?.primaryAsset).toEqual({
      name: 'Yapper-1.3.0-202612061200-universal.dmg',
      arch: 'universal',
      kind: 'dmg',
      downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg',
      size: 44_669_337,
      sha256: 'bbb222',
    });
    expect(release?.windows?.primaryAsset).toEqual({
      name: 'Yapper_1.3.0_x64-setup.exe',
      arch: 'x86_64',
      kind: 'nsis',
      downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe',
      size: 29_779_558,
      sha256: 'ccc333',
    });
    expect(release?.windows?.secondaryAsset).toEqual({
      name: 'Yapper_1.3.0_x64_en-US.msi',
      arch: 'x86_64',
      kind: 'msi',
      downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64_en-US.msi',
      size: 32_715_571,
      sha256: 'ddd444',
    });
  });

  it('falls back to arm64 DMG on macOS when universal is absent', () => {
    const release = parseLatestReleases({
      channel: 'stable',
      platforms: {
        macos: {
          version: '1.3.1',
          build: '202612071000',
          published_at: '2026-12-07T10:00:00Z',
          notes: '',
          artifacts: [
            {
              arch: 'x86_64',
              kind: 'dmg',
              file: 'Yapper-1.3.1-202612071000-x86_64.dmg',
              size: 19_000_000,
              sha256: 'eee555',
              download_url: '/api/v1/releases/download/stable/202612071000/Yapper-1.3.1-202612071000-x86_64.dmg',
            },
            {
              arch: 'arm64',
              kind: 'dmg',
              file: 'Yapper-1.3.1-202612071000-arm64.dmg',
              size: 18_500_000,
              sha256: 'fff666',
              download_url: '/api/v1/releases/download/stable/202612071000/Yapper-1.3.1-202612071000-arm64.dmg',
            },
          ],
        },
      },
    });

    expect(release?.macos?.primaryAsset?.arch).toBe('arm64');
    expect(release?.macos?.primaryAsset?.name).toBe('Yapper-1.3.1-202612071000-arm64.dmg');
    expect(release?.windows).toBeNull();
  });

  it('handles MSI-only Windows releases and independent platform builds', () => {
    const release = parseLatestReleases({
      channel: 'stable',
      platforms: {
        macos: {
          version: '1.3.0',
          build: '202612061200',
          published_at: '2026-12-06T12:00:00Z',
          notes: 'macOS note',
          artifacts: [
            {
              arch: 'universal',
              kind: 'dmg',
              file: 'Yapper-1.3.0-202612061200-universal.dmg',
              size: 40_000_000,
              sha256: 'macsha',
              download_url: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg',
            },
          ],
        },
        windows: {
          version: '1.3.1',
          build: '202612071500',
          published_at: '2026-12-07T15:00:00Z',
          notes: 'Windows hotfix',
          artifacts: [
            {
              arch: 'x86_64',
              kind: 'msi',
              file: 'Yapper_1.3.1_x64_en-US.msi',
              size: 31_000_000,
              sha256: 'winsha',
              download_url: '/api/v1/releases/download/stable/202612071500/Yapper_1.3.1_x64_en-US.msi',
            },
          ],
        },
      },
    });

    expect(release?.version).toBe('1.3.1');
    expect(release?.build).toBe('202612071500');
    expect(release?.notes).toBe('Windows hotfix');
    expect(release?.windows?.primaryAsset?.kind).toBe('msi');
    expect(release?.windows?.secondaryAsset).toBeNull();
    expect(release?.macos?.version).toBe('1.3.0');
  });

  it('returns null when nothing is published or artifacts have no safe download URL', () => {
    expect(parseLatestReleases({ channel: 'stable', platforms: {} })).toBeNull();
    expect(
      parseLatestReleases({
        channel: 'stable',
        platforms: {
          macos: {
            version: '1.3.0',
            build: '202612061200',
            published_at: '2026-12-06T12:00:00Z',
            artifacts: [
              {
                arch: 'universal',
                kind: 'dmg',
                file: 'Yapper.dmg',
                size: 100,
                sha256: 'abc',
                download_url: 'javascript:alert(1)',
              },
            ],
          },
        },
      }),
    ).toBeNull();
  });

  it('detects client platform from user agent and platform hints', () => {
    expect(detectClientPlatform('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', 'MacIntel')).toBe('macos');
    expect(detectClientPlatform('Mozilla/5.0 (Windows NT 10.0; Win64; x64)', 'Win32')).toBe('windows');
    expect(detectClientPlatform('Mozilla/5.0 (X11; Linux x86_64)', 'Linux x86_64')).toBe('other');
  });

  it('formats file sizes, dates, and version labels cleanly', () => {
    expect(formatBytes(0)).toBe('');
    expect(formatBytes(512)).toBe('512 B');
    expect(formatBytes(2048)).toBe('2 KB');
    expect(formatBytes(44_669_337)).toBe('42.6 MB');
    expect(formatReleaseDate('2026-12-03T14:20:00Z')).toBe('2026-12-03');
    expect(formatReleaseDate('invalid')).toBe('');
    expect(formatVersionLabel('1.3.0')).toBe('v1.3.0');
    expect(formatVersionLabel('v1.3.0')).toBe('v1.3.0');
    expect(formatVersionLabel('')).toBe('');
  });

  it('parses plain text and markdown release notes into structured blocks', () => {
    expect(parseReleaseNotes('Improved reliability.\n\nFixed crash on launch.')).toEqual([
      { kind: 'paragraph', text: 'Improved reliability.' },
      { kind: 'paragraph', text: 'Fixed crash on launch.' },
    ]);

    const blocks = parseReleaseNotes(
      "## What's Changed\n* Added **team sharing**\n- Fixed `fn` shortcut",
    );
    expect(blocks).toEqual([
      { kind: 'heading', text: "What's Changed" },
      {
        kind: 'list',
        items: ['Added team sharing', 'Fixed fn shortcut'],
      },
    ]);
  });

  it('fetches from team server API with session cookie and caches in memory', async () => {
    const fetchMock = vi.fn(async () =>
      new Response(
        JSON.stringify({
          channel: 'stable',
          platforms: {
            macos: {
              version: '1.4.0',
              build: '202612061200',
              published_at: '2026-12-06T12:00:00Z',
              notes: 'Ready',
              artifacts: [
                {
                  arch: 'universal',
                  kind: 'dmg',
                  file: 'Yapper-1.4.0-202612061200-universal.dmg',
                  size: 40_000_000,
                  sha256: 'deadbeef',
                  download_url: '/api/v1/releases/download/stable/202612061200/Yapper-1.4.0-202612061200-universal.dmg',
                },
              ],
            },
          },
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal('fetch', fetchMock);

    const first = await fetchLatestClientRelease({ now: 1_000 });
    expect(first.status).toBe('ready');
    expect(first.release?.version).toBe('1.4.0');
    expect(first.release?.macos?.primaryAsset?.downloadUrl).toBe(
      '/api/v1/releases/download/stable/202612061200/Yapper-1.4.0-202612061200-universal.dmg',
    );
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/releases/latest?channel=stable');
    expect(init.credentials).toBe('include');

    // Within 60s TTL: served from memory cache without another network call.
    const cached = await fetchLatestClientRelease({ now: 30_000 });
    expect(cached.status).toBe('ready');
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Force refresh bypasses memory cache.
    const forced = await fetchLatestClientRelease({ force: true, now: 31_000 });
    expect(forced.status).toBe('ready');
    expect(fetchMock).toHaveBeenCalledTimes(2);

    // After TTL expires: refetches.
    const expired = await fetchLatestClientRelease({ now: 100_000 });
    expect(expired.status).toBe('ready');
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it('maps empty platforms, 401 expiry, and server errors cleanly without caching errors', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ channel: 'stable', platforms: {} }), { status: 200 })),
    );
    const emptyRes = await fetchLatestClientRelease({ force: true });
    expect(emptyRes).toEqual({ release: null, status: 'empty' });

    clearReleaseCache();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ error: 'unauthorized' }), { status: 401 })),
    );
    const unauthRes = await fetchLatestClientRelease();
    expect(unauthRes.status).toBe('error');
    expect(unauthRes.statusCode).toBe(401);
    expect(unauthRes.error).toBe('unauthorized');

    // Errors are not cached, so a subsequent call hits the server again.
    const retryMock = vi.fn(
      async () => new Response(JSON.stringify({ error: 'upstream failed' }), { status: 502 }),
    );
    vi.stubGlobal('fetch', retryMock);
    const errRes = await fetchLatestClientRelease();
    expect(retryMock).toHaveBeenCalledTimes(1);
    expect(errRes.status).toBe('error');
    expect(errRes.statusCode).toBe(502);
    expect(errRes.error).toBe('upstream failed');
  });
});
