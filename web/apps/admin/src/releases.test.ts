import { describe, expect, it, vi } from 'vitest';
import {
  detectClientPlatform,
  fetchLatestClientRelease,
  formatBytes,
  formatReleaseDate,
  parseGitHubRelease,
  parseReleaseNotes,
} from './releases';

describe('client release helpers', () => {
  it('parses macOS DMG, Windows EXE/MSI and matching SHA-256 assets', () => {
    const release = parseGitHubRelease(
      {
        tag_name: 'v1.3.0',
        name: 'Yapper v1.3.0',
        published_at: '2026-12-03T14:20:00Z',
        html_url: 'https://github.com/othorizon/yapper/releases/tag/v1.3.0',
        body: "## What's Changed\n* Fix dictation\n",
        assets: [
          {
            name: 'Yapper-1.3.0-202612031420-arm64.dmg',
            browser_download_url: 'https://example.com/arm64.dmg',
            size: 20_000_000,
          },
          {
            name: 'Yapper-1.3.0-202612031420-universal.dmg',
            browser_download_url: 'https://example.com/universal.dmg',
            size: 44_669_337,
          },
          {
            name: 'Yapper-1.3.0-202612031420-universal.dmg.sha256',
            browser_download_url: 'https://example.com/universal.dmg.sha256',
            size: 110,
          },
          {
            name: 'Yapper_1.3.0_x64-setup.exe',
            browser_download_url: 'https://example.com/setup.exe',
            size: 29_779_558,
          },
          {
            name: 'Yapper_1.3.0_x64-setup.exe.sha256',
            browser_download_url: 'https://example.com/setup.exe.sha256',
            size: 98,
          },
          {
            name: 'Yapper_1.3.0_x64_en-US.msi',
            browser_download_url: 'https://example.com/setup.msi',
            size: 32_715_571,
          },
        ],
      },
      'othorizon/yapper',
    );

    expect(release.tagName).toBe('v1.3.0');
    expect(release.macDmg).toEqual({
      name: 'Yapper-1.3.0-202612031420-universal.dmg',
      downloadUrl: 'https://example.com/universal.dmg',
      size: 44_669_337,
      sha256Url: 'https://example.com/universal.dmg.sha256',
    });
    expect(release.winExe).toEqual({
      name: 'Yapper_1.3.0_x64-setup.exe',
      downloadUrl: 'https://example.com/setup.exe',
      size: 29_779_558,
      sha256Url: 'https://example.com/setup.exe.sha256',
    });
    expect(release.winMsi).toEqual({
      name: 'Yapper_1.3.0_x64_en-US.msi',
      downloadUrl: 'https://example.com/setup.msi',
      size: 32_715_571,
      sha256Url: null,
    });
  });

  it('detects client platform from user agent and platform hints', () => {
    expect(detectClientPlatform('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', 'MacIntel')).toBe('macos');
    expect(detectClientPlatform('Mozilla/5.0 (Windows NT 10.0; Win64; x64)', 'Win32')).toBe('windows');
    expect(detectClientPlatform('Mozilla/5.0 (X11; Linux x86_64)', 'Linux x86_64')).toBe('other');
  });

  it('formats file sizes and dates cleanly', () => {
    expect(formatBytes(0)).toBe('');
    expect(formatBytes(512)).toBe('512 B');
    expect(formatBytes(2048)).toBe('2 KB');
    expect(formatBytes(44_669_337)).toBe('42.6 MB');
    expect(formatReleaseDate('2026-12-03T14:20:00Z')).toBe('2026-12-03');
    expect(formatReleaseDate('invalid')).toBe('');
  });

  it('parses markdown release notes into safe structured blocks', () => {
    const blocks = parseReleaseNotes(
      "## What's Changed\n* Added **team sharing** in [PR #12](https://github.com/othorizon/yapper/pull/12)\n- Fixed `fn` shortcut\n\n**Full Changelog**: https://github.com/othorizon/yapper/compare/v1.2.0...v1.3.0",
    );
    expect(blocks).toEqual([
      { kind: 'heading', text: "What's Changed" },
      {
        kind: 'list',
        items: ['Added team sharing in PR #12', 'Fixed fn shortcut'],
      },
      {
        kind: 'paragraph',
        text: 'Full Changelog: https://github.com/othorizon/yapper/compare/v1.2.0...v1.3.0',
      },
    ]);
  });

  it('handles 404 empty releases and HTTP errors gracefully', async () => {
    const fetch404 = vi.fn().mockResolvedValue({ ok: false, status: 404 });
    const emptyRes = await fetchLatestClientRelease({
      force: true,
      repo: 'othorizon/yapper',
      fetchImpl: fetch404 as unknown as typeof fetch,
    });
    expect(emptyRes.status).toBe('empty');
    expect(emptyRes.release).toBeNull();
    expect(emptyRes.releasesPageUrl).toBe('https://github.com/othorizon/yapper/releases');

    const fetch403 = vi.fn().mockResolvedValue({ ok: false, status: 403 });
    const errRes = await fetchLatestClientRelease({
      force: true,
      repo: 'othorizon/yapper',
      fetchImpl: fetch403 as unknown as typeof fetch,
    });
    expect(errRes.status).toBe('error');
    expect(errRes.error).toBe('HTTP 403');
  });

  it('fetches and parses latest GitHub release', async () => {
    const fetchOk = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        tag_name: 'v1.4.0',
        published_at: '2026-12-04T00:00:00Z',
        html_url: 'https://github.com/othorizon/yapper/releases/tag/v1.4.0',
        body: '- Ready',
        assets: [
          {
            name: 'Yapper-1.4.0-202612040000-universal.dmg',
            browser_download_url: 'https://github.com/othorizon/yapper/releases/download/v1.4.0/Yapper.dmg',
            size: 40_000_000,
          },
        ],
      }),
    });

    const res = await fetchLatestClientRelease({
      force: true,
      repo: 'othorizon/yapper',
      fetchImpl: fetchOk as unknown as typeof fetch,
    });

    expect(res.status).toBe('ready');
    expect(res.release?.tagName).toBe('v1.4.0');
    expect(res.release?.macDmg?.downloadUrl).toContain('Yapper.dmg');
    expect(fetchOk).toHaveBeenCalledWith(
      'https://api.github.com/repos/othorizon/yapper/releases/latest',
      expect.objectContaining({
        headers: { Accept: 'application/vnd.github+json' },
      }),
    );
  });
});
