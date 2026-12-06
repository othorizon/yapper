import { createI18n } from '@blurt/i18n';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ClientDownloadsSection, type ClientReleaseState } from './ClientDownloads';
import { CATALOGS, setLangPick } from './i18n';

const zh = createI18n(CATALOGS, 'zh-Hans', { region: '' });

function baseState(overrides: Partial<ClientReleaseState> = {}): ClientReleaseState {
  return {
    loading: false,
    status: 'empty',
    release: null,
    platform: 'macos',
    refresh: vi.fn(),
    ...overrides,
  };
}

describe('ClientDownloadsSection rendering', () => {
  beforeEach(() => {
    setLangPick('zh-Hans');
  });

  afterEach(() => {
    setLangPick('auto');
  });

  it('renders a plain empty state with no GitHub link when nothing is published', () => {
    const html = renderToStaticMarkup(createElement(ClientDownloadsSection, { state: baseState({ status: 'empty' }) }));
    expect(html).toContain(zh.t('downloads.empty'));
    expect(html).not.toMatch(/github/i);
  });

  it('renders an error state with retry button and no GitHub link', () => {
    const html = renderToStaticMarkup(
      createElement(ClientDownloadsSection, { state: baseState({ status: 'error', error: 'HTTP 500' }) }),
    );
    expect(html).toContain(zh.t('downloads.error.title'));
    expect(html).toContain(zh.t('downloads.error.body'));
    expect(html).toContain(zh.t('common_ui.retry'));
    expect(html).not.toMatch(/github/i);
  });

  it('renders macOS and Windows downloads with version, build, sha256, notes, and no GitHub links', () => {
    const html = renderToStaticMarkup(
      createElement(ClientDownloadsSection, {
        state: baseState({
          status: 'ready',
          platform: 'macos',
          release: {
            channel: 'stable',
            version: '1.3.0',
            build: '202612061200',
            publishedAt: '2026-12-06T12:00:00Z',
            notes: 'Plain text release notes.',
            macos: {
              version: '1.3.0',
              build: '202612061200',
              publishedAt: '2026-12-06T12:00:00Z',
              notes: 'Plain text release notes.',
              primaryAsset: {
                name: 'Yapper-1.3.0-202612061200-universal.dmg',
                arch: 'universal',
                kind: 'dmg',
                downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg',
                size: 18_977_211,
                sha256: 'abc123def456',
              },
              secondaryAsset: null,
            },
            windows: {
              version: '1.3.0',
              build: '202612061200',
              publishedAt: '2026-12-06T12:00:00Z',
              notes: 'Plain text release notes.',
              primaryAsset: {
                name: 'Yapper_1.3.0_x64-setup.exe',
                arch: 'x86_64',
                kind: 'nsis',
                downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe',
                size: 29_779_558,
                sha256: 'winnsissha',
              },
              secondaryAsset: {
                name: 'Yapper_1.3.0_x64_en-US.msi',
                arch: 'x86_64',
                kind: 'msi',
                downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64_en-US.msi',
                size: 32_715_571,
                sha256: 'winmsisha',
              },
            },
          },
        }),
      }),
    );

    expect(html).toContain('v1.3.0');
    expect(html).toContain('v1.3.0 (202612061200)');
    expect(html).toContain(zh.t('downloads.published_at', { date: '2026-12-06' }));
    expect(html).toContain('/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg');
    expect(html).toContain('/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64-setup.exe');
    expect(html).toContain('/api/v1/releases/download/stable/202612061200/Yapper_1.3.0_x64_en-US.msi');
    expect(html).toContain('SHA-256');
    expect(html).toContain('abc123def456');
    expect(html).toContain('winnsissha');
    expect(html).toContain('Plain text release notes.');
    expect(html).not.toMatch(/github/i);
  });

  it('renders a plain per-platform empty state when only one platform is published', () => {
    const html = renderToStaticMarkup(
      createElement(ClientDownloadsSection, {
        state: baseState({
          status: 'ready',
          platform: 'macos',
          release: {
            channel: 'stable',
            version: '1.3.0',
            build: '202612061200',
            publishedAt: '2026-12-06T12:00:00Z',
            notes: '',
            macos: {
              version: '1.3.0',
              build: '202612061200',
              publishedAt: '2026-12-06T12:00:00Z',
              notes: '',
              primaryAsset: {
                name: 'Yapper-1.3.0-202612061200-arm64.dmg',
                arch: 'arm64',
                kind: 'dmg',
                downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-arm64.dmg',
                size: 18_000_000,
                sha256: 'arm64sha',
              },
              secondaryAsset: null,
            },
            windows: null,
          },
        }),
      }),
    );

    expect(html).toContain(zh.t('downloads.mac.arm64'));
    expect(html).toContain(zh.t('downloads.platform_unavailable', { platform: 'Windows' }));
    expect(html).toContain(zh.t('downloads.no_notes'));
    expect(html).not.toMatch(/github/i);
  });

  it('shows per-platform version and notes when macOS and Windows have different builds', () => {
    const html = renderToStaticMarkup(
      createElement(ClientDownloadsSection, {
        state: baseState({
          status: 'ready',
          platform: 'windows',
          release: {
            channel: 'stable',
            version: '1.3.1',
            build: '202612071500',
            publishedAt: '2026-12-07T15:00:00Z',
            notes: 'Windows hotfix',
            macos: {
              version: '1.3.0',
              build: '202612061200',
              publishedAt: '2026-12-06T12:00:00Z',
              notes: 'macOS release note',
              primaryAsset: {
                name: 'Yapper-1.3.0-202612061200-universal.dmg',
                arch: 'universal',
                kind: 'dmg',
                downloadUrl: '/api/v1/releases/download/stable/202612061200/Yapper-1.3.0-202612061200-universal.dmg',
                size: 40_000_000,
                sha256: 'macsha',
              },
              secondaryAsset: null,
            },
            windows: {
              version: '1.3.1',
              build: '202612071500',
              publishedAt: '2026-12-07T15:00:00Z',
              notes: 'Windows hotfix',
              primaryAsset: {
                name: 'Yapper_1.3.1_x64-setup.exe',
                arch: 'x86_64',
                kind: 'nsis',
                downloadUrl: '/api/v1/releases/download/stable/202612071500/Yapper_1.3.1_x64-setup.exe',
                size: 29_000_000,
                sha256: 'winsha',
              },
              secondaryAsset: null,
            },
          },
        }),
      }),
    );

    expect(html).toContain('v1.3.0 (202612061200) · 2026-12-06');
    expect(html).toContain('v1.3.1 (202612071500) · 2026-12-07');
    expect(html).toContain('macOS release note');
    expect(html).toContain('Windows hotfix');
    expect(html).not.toMatch(/github/i);
  });
});
