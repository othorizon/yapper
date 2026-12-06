import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { t } from './i18n';
import {
  clearReleaseCache,
  detectClientPlatform,
  fetchLatestClientRelease,
  formatBytes,
  formatReleaseDate,
  formatVersionLabel,
  parseReleaseNotes,
  type ClientPlatform,
  type ClientRelease,
  type PlatformClientRelease,
} from './releases';

export interface ClientReleaseState {
  loading: boolean;
  status: 'loading' | 'ready' | 'empty' | 'error';
  release: ClientRelease | null;
  error?: string;
  platform: ClientPlatform;
  refresh: (force?: boolean) => void;
}

export function useLatestClientRelease(enabled = true): ClientReleaseState {
  const [status, setStatus] = useState<'loading' | 'ready' | 'empty' | 'error'>('loading');
  const [release, setRelease] = useState<ClientRelease | null>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const platform = useMemo(() => detectClientPlatform(), []);
  const requestSeqRef = useRef(0);

  const load = useCallback(async (force = false) => {
    const seq = ++requestSeqRef.current;
    setStatus('loading');
    setError(undefined);
    const result = await fetchLatestClientRelease({ force });
    if (requestSeqRef.current !== seq) return;
    setRelease(result.release);
    setError(result.error);
    setStatus(result.status);
  }, []);

  useEffect(() => {
    if (!enabled) {
      requestSeqRef.current += 1;
      clearReleaseCache();
      setRelease(null);
      setError(undefined);
      setStatus('loading');
      return;
    }
    void load(false);
  }, [enabled, load]);

  return {
    loading: status === 'loading',
    status,
    release,
    error,
    platform,
    refresh: (force = true) => {
      if (!enabled) return;
      void load(force);
    },
  };
}

function AppleIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <path d="M18.71 19.5c-.83 1.24-1.71 2.45-3.05 2.47-1.34.03-1.77-.79-3.29-.79-1.53 0-2 .77-3.27.82-1.31.05-2.3-1.32-3.14-2.53C4.25 17 2.94 12.45 4.7 9.39c.87-1.52 2.43-2.48 4.12-2.51 1.28-.02 2.5.87 3.29.87.78 0 2.26-1.07 3.8-.91.65.03 2.47.26 3.64 1.98-.09.06-2.17 1.28-2.15 3.81.03 3.02 2.65 4.03 2.68 4.04-.03.07-.42 1.44-1.37 2.83M15.96 6.33c.67-.81 1.12-1.94 1-3.08-.96.04-2.13.64-2.82 1.45-.61.7-.15 1.85-1.01 2.96 1.07.08 2.16-.52 2.83-1.33z" />
    </svg>
  );
}

function WindowsIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <path d="M3 5.55 10.35 4.5v7.1H3V5.55zm0 12.9 7.35 1.05v-7.05H3v6zm8.25 1.17L21 21v-8.55h-9.75v7.17zm0-15.24v7.22H21V3l-9.75 1.38z" />
    </svg>
  );
}

function DownloadIcon() {
  return (
    <svg
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
      <polyline points="7 10 12 15 17 10" />
      <line x1="12" y1="15" x2="12" y2="3" />
    </svg>
  );
}

function ReleaseNotesContent({ body }: { body: string }) {
  const blocks = useMemo(() => parseReleaseNotes(body), [body]);
  if (blocks.length === 0) {
    return <p className="muted small">{t('downloads.no_notes')}</p>;
  }
  return (
    <div className="release-notes-body">
      {blocks.map((block, index) => {
        if (block.kind === 'heading') {
          return (
            <h4 key={index} className="release-notes-heading">
              {block.text}
            </h4>
          );
        }
        if (block.kind === 'list' && block.items) {
          return (
            <ul key={index} className="release-notes-list">
              {block.items.map((item, itemIdx) => (
                <li key={itemIdx}>{item}</li>
              ))}
            </ul>
          );
        }
        return (
          <p key={index} className="release-notes-para">
            {block.text}
          </p>
        );
      })}
    </div>
  );
}

function macSubtitleForArch(arch: string | undefined): string {
  if (arch === 'arm64') return t('downloads.mac.arm64');
  if (arch === 'x86_64') return t('downloads.mac.x86_64');
  return t('downloads.mac.universal');
}

function PlatformDownloadCard({
  kind,
  recommended,
  platformRelease,
  showPlatformVersion,
}: {
  kind: 'macos' | 'windows';
  recommended: boolean;
  platformRelease: PlatformClientRelease | null;
  showPlatformVersion: boolean;
}) {
  const [copiedSha, setCopiedSha] = useState(false);
  const isMac = kind === 'macos';
  const title = isMac ? 'macOS' : 'Windows';
  const primaryAsset = platformRelease?.primaryAsset ?? null;
  const secondaryAsset = platformRelease?.secondaryAsset ?? null;
  const subtitle = isMac ? macSubtitleForArch(primaryAsset?.arch) : t('downloads.windows.subtitle');
  const primaryBtnLabel = isMac ? t('downloads.download_mac') : t('downloads.download_windows');
  const primarySize = primaryAsset ? formatBytes(primaryAsset.size) : '';
  const secondarySize = secondaryAsset ? formatBytes(secondaryAsset.size) : '';

  useEffect(() => {
    setCopiedSha(false);
  }, [primaryAsset?.sha256]);

  async function copySha256(value: string) {
    if (!value) return;
    try {
      await navigator.clipboard.writeText(value);
      setCopiedSha(true);
      setTimeout(() => setCopiedSha(false), 2000);
    } catch {
      // Clipboard API unavailable
    }
  }

  const platformMeta =
    showPlatformVersion && platformRelease
      ? [
          platformRelease.build
            ? `${formatVersionLabel(platformRelease.version)} (${platformRelease.build})`
            : formatVersionLabel(platformRelease.version),
          formatReleaseDate(platformRelease.publishedAt),
        ]
          .filter(Boolean)
          .join(' · ')
      : '';

  return (
    <div className={`card dl-card ${recommended ? 'recommended' : ''}`}>
      <div className="dl-card-top">
        <div className="dl-platform">
          <div className="dl-icon">{isMac ? <AppleIcon /> : <WindowsIcon />}</div>
          <div>
            <h3>{title}</h3>
            <p className="muted">{subtitle}</p>
          </div>
        </div>
        {recommended && <span className="rec-badge">{t('downloads.current_os')}</span>}
      </div>

      {platformMeta && <div className="dl-platform-version muted">{platformMeta}</div>}

      {primaryAsset ? (
        <>
          <div className="dl-file-meta">
            <div className="dl-file-row">
              <span className="dl-file-name" title={primaryAsset.name}>
                {primaryAsset.name}
              </span>
              {primarySize && <span className="dl-file-size">{primarySize}</span>}
            </div>
            {primaryAsset.sha256 && (
              <div className="dl-checksum-row">
                <span className="dl-checksum-label">SHA-256</span>
                <code className="dl-checksum-value" title={primaryAsset.sha256}>
                  {primaryAsset.sha256}
                </code>
                <button
                  className="btn-ghost small dl-checksum-copy"
                  type="button"
                  onClick={() => void copySha256(primaryAsset.sha256)}
                >
                  {copiedSha ? t('common_ui.copied') : t('common_ui.copy')}
                </button>
              </div>
            )}
          </div>
          <div className="dl-actions">
            <a
              className={recommended ? 'btn-primary' : 'btn-secondary'}
              href={primaryAsset.downloadUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              <DownloadIcon />
              <span>{primaryBtnLabel}</span>
            </a>
            {secondaryAsset && (
              <a
                className="btn-secondary"
                href={secondaryAsset.downloadUrl}
                target="_blank"
                rel="noopener noreferrer"
                title={secondaryAsset.sha256 ? `SHA-256: ${secondaryAsset.sha256}` : secondaryAsset.name}
              >
                {secondarySize ? t('downloads.msi_with_size', { size: secondarySize }) : t('downloads.msi')}
              </a>
            )}
          </div>
        </>
      ) : (
        <div className="dl-empty-platform">
          <p className="muted">{t('downloads.platform_unavailable', { platform: title })}</p>
        </div>
      )}
    </div>
  );
}

export function ClientDownloadsSection({ state }: { state: ClientReleaseState }) {
  const [copiedServer, setCopiedServer] = useState(false);
  const serverUrl = typeof window !== 'undefined' ? window.location.origin : '';
  const { status, release, platform, refresh } = state;
  const versionLabel = release ? formatVersionLabel(release.version) : '';
  const publishedDate = release ? formatReleaseDate(release.publishedAt) : '';
  const isWin = platform === 'windows';
  const isMac = platform === 'macos';

  const platformsDiffer = Boolean(
    release?.macos &&
      release?.windows &&
      (release.macos.version !== release.windows.version || release.macos.build !== release.windows.build),
  );

  const separateNotes = Boolean(
    release?.macos?.notes && release?.windows?.notes && release.macos.notes !== release.windows.notes,
  );

  async function copyServerUrl() {
    if (!serverUrl) return;
    try {
      await navigator.clipboard.writeText(serverUrl);
      setCopiedServer(true);
      setTimeout(() => setCopiedServer(false), 2000);
    } catch {
      // Clipboard API unavailable
    }
  }

  const macCard = release ? (
    <PlatformDownloadCard
      key="macos"
      kind="macos"
      recommended={isMac}
      platformRelease={release.macos}
      showPlatformVersion={platformsDiffer}
    />
  ) : null;

  const winCard = release ? (
    <PlatformDownloadCard
      key="windows"
      kind="windows"
      recommended={isWin}
      platformRelease={release.windows}
      showPlatformVersion={platformsDiffer}
    />
  ) : null;

  return (
    <section>
      <div className="section-head dl-section-head">
        <h2>{t('downloads.title')}</h2>
        <div className="dl-meta-row">
          {status === 'loading' && <span className="dl-tag">{t('downloads.checking')}</span>}
          {status === 'ready' && release && (
            <>
              {versionLabel && (
                <span className="dl-tag version">
                  {release.build ? `${versionLabel} (${release.build})` : versionLabel}
                </span>
              )}
              {publishedDate && <span className="dl-tag">{t('downloads.published_at', { date: publishedDate })}</span>}
            </>
          )}
          <button
            className="btn-secondary small"
            type="button"
            disabled={status === 'loading'}
            onClick={() => refresh(true)}
          >
            {t('downloads.refresh')}
          </button>
        </div>
      </div>

      {status === 'loading' && (
        <div className="dl-grid">
          <div className="card dl-card">
            <div className="skel" style={{ height: 38, width: '60%' }} />
            <div className="skel" style={{ height: 32, width: '100%' }} />
            <div className="skel" style={{ height: 34, width: '44%' }} />
          </div>
          <div className="card dl-card">
            <div className="skel" style={{ height: 38, width: '60%' }} />
            <div className="skel" style={{ height: 32, width: '100%' }} />
            <div className="skel" style={{ height: 34, width: '44%' }} />
          </div>
        </div>
      )}

      {status === 'empty' && (
        <div className="card dl-fallback">
          <h3>{t('downloads.empty')}</h3>
        </div>
      )}

      {status === 'error' && (
        <div className="card dl-fallback">
          <h3>{t('downloads.error.title')}</h3>
          <p className="muted">{t('downloads.error.body')}</p>
          <div className="dl-fallback-actions">
            <button className="btn-primary" type="button" onClick={() => refresh(true)}>
              {t('common_ui.retry')}
            </button>
          </div>
        </div>
      )}

      {status === 'ready' && release && (
        <div className="dl-grid">{isWin ? [winCard, macCard] : [macCard, winCard]}</div>
      )}

      {serverUrl && (
        <div className="card dl-server-card mt">
          <div className="dl-server-info">
            <div className="dl-server-title">{t('downloads.server.title')}</div>
            <div className="muted small">{t('downloads.server.desc')}</div>
          </div>
          <div className="dl-server-copy">
            <code>{serverUrl}</code>
            <button className="btn-secondary" type="button" onClick={() => void copyServerUrl()}>
              {copiedServer ? t('common_ui.copied') : t('common_ui.copy')}
            </button>
          </div>
        </div>
      )}

      {status === 'ready' && release && (
        <div className="card dl-notes-card mt">
          <div className="dl-notes-head">
            <h3>{t('downloads.notes_title')}</h3>
          </div>
          {separateNotes ? (
            <div className="dl-notes-split">
              {release.macos?.notes && (
                <div>
                  <h4 className="release-notes-heading">macOS</h4>
                  <ReleaseNotesContent body={release.macos.notes} />
                </div>
              )}
              {release.windows?.notes && (
                <div>
                  <h4 className="release-notes-heading">Windows</h4>
                  <ReleaseNotesContent body={release.windows.notes} />
                </div>
              )}
            </div>
          ) : (
            <ReleaseNotesContent body={release.notes} />
          )}
        </div>
      )}
    </section>
  );
}
