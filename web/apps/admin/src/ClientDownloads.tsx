import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  detectClientPlatform,
  fetchLatestClientRelease,
  formatBytes,
  formatReleaseDate,
  getReleasesPageUrl,
  parseReleaseNotes,
  type ClientPlatform,
  type ClientRelease,
  type ReleaseAsset,
} from './releases';

export interface ClientReleaseState {
  loading: boolean;
  status: 'loading' | 'ready' | 'empty' | 'error';
  release: ClientRelease | null;
  releasesPageUrl: string;
  platform: ClientPlatform;
  refresh: (force?: boolean) => void;
}

export function useLatestClientRelease(): ClientReleaseState {
  const [status, setStatus] = useState<'loading' | 'ready' | 'empty' | 'error'>('loading');
  const [release, setRelease] = useState<ClientRelease | null>(null);
  const [releasesPageUrl, setReleasesPageUrl] = useState(() => getReleasesPageUrl());
  const platform = useMemo(() => detectClientPlatform(), []);

  const load = useCallback(async (force = false) => {
    setStatus('loading');
    const result = await fetchLatestClientRelease({ force });
    setReleasesPageUrl(result.releasesPageUrl);
    setRelease(result.release);
    setStatus(result.status);
  }, []);

  useEffect(() => {
    void load(false);
  }, [load]);

  return {
    loading: status === 'loading',
    status,
    release,
    releasesPageUrl,
    platform,
    refresh: (force = true) => {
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
    return <p className="muted small">暂无更新说明。</p>;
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

function PlatformDownloadCard({
  kind,
  recommended,
  primaryAsset,
  secondaryAsset,
  releasesPageUrl,
}: {
  kind: 'macos' | 'windows';
  recommended: boolean;
  primaryAsset: ReleaseAsset | null;
  secondaryAsset?: ReleaseAsset | null;
  releasesPageUrl: string;
}) {
  const isMac = kind === 'macos';
  const title = isMac ? 'macOS' : 'Windows';
  const subtitle = isMac ? '适用于 Apple 芯片与 Intel 处理器' : '适用于 Windows 10 及以上（64 位）';
  const primaryBtnLabel = isMac ? '下载 macOS 版' : '下载 Windows 版';
  const primarySize = primaryAsset ? formatBytes(primaryAsset.size) : '';
  const secondarySize = secondaryAsset ? formatBytes(secondaryAsset.size) : '';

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
        {recommended && <span className="rec-badge">当前系统</span>}
      </div>

      {primaryAsset ? (
        <>
          <div className="dl-file-meta">
            <span className="dl-file-name" title={primaryAsset.name}>
              {primaryAsset.name}
            </span>
            {primarySize && <span className="dl-file-size">{primarySize}</span>}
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
              >
                {secondarySize ? `MSI 安装包（${secondarySize}）` : 'MSI 安装包'}
              </a>
            )}
            {primaryAsset.sha256Url && (
              <a
                className="btn-ghost"
                href={primaryAsset.sha256Url}
                target="_blank"
                rel="noopener noreferrer"
              >
                SHA-256 校验文件
              </a>
            )}
          </div>
        </>
      ) : (
        <div className="dl-empty-platform">
          <p className="muted">此版本未提供 {title} 安装包。</p>
          <a
            className="btn-secondary"
            href={releasesPageUrl}
            target="_blank"
            rel="noopener noreferrer"
          >
            在 GitHub 查看 ↗
          </a>
        </div>
      )}
    </div>
  );
}

export function ClientDownloadsSection({ state }: { state: ClientReleaseState }) {
  const [copiedServer, setCopiedServer] = useState(false);
  const serverUrl = typeof window !== 'undefined' ? window.location.origin : '';
  const { status, release, releasesPageUrl, platform, refresh } = state;
  const publishedDate = release ? formatReleaseDate(release.publishedAt) : '';
  const isWin = platform === 'windows';
  const isMac = platform === 'macos';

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
      primaryAsset={release.macDmg}
      releasesPageUrl={release.htmlUrl || releasesPageUrl}
    />
  ) : null;

  const winCard = release ? (
    <PlatformDownloadCard
      key="windows"
      kind="windows"
      recommended={isWin}
      primaryAsset={release.winExe ?? release.winMsi}
      secondaryAsset={release.winExe && release.winMsi ? release.winMsi : null}
      releasesPageUrl={release.htmlUrl || releasesPageUrl}
    />
  ) : null;

  return (
    <section>
      <div className="section-head dl-section-head">
        <h2>客户端下载</h2>
        <div className="dl-meta-row">
          {status === 'loading' && <span className="dl-tag">正在获取最新版本…</span>}
          {status === 'ready' && release && (
            <>
              <span className="dl-tag version">{release.tagName}</span>
              {publishedDate && <span className="dl-tag">发布于 {publishedDate}</span>}
            </>
          )}
          <a
            className="btn-ghost"
            href={releasesPageUrl}
            target="_blank"
            rel="noopener noreferrer"
          >
            全部版本 ↗
          </a>
          <button
            className="btn-secondary small"
            type="button"
            disabled={status === 'loading'}
            onClick={() => refresh(true)}
          >
            刷新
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

      {(status === 'empty' || status === 'error') && (
        <div className="card dl-fallback">
          <h3>{status === 'empty' ? '尚未发布正式版本' : '无法获取最新版本'}</h3>
          <p className="muted">
            {status === 'empty'
              ? '请前往 GitHub 查看全部版本。'
              : '请重试，或前往 GitHub 查看全部版本。'}
          </p>
          <div className="dl-fallback-actions">
            <a
              className="btn-primary"
              href={releasesPageUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              在 GitHub 查看 ↗
            </a>
            {status === 'error' && (
              <button className="btn-secondary" type="button" onClick={() => refresh(true)}>
                重试
              </button>
            )}
          </div>
        </div>
      )}

      {status === 'ready' && release && (
        <div className="dl-grid">{isWin ? [winCard, macCard] : [macCard, winCard]}</div>
      )}

      {serverUrl && (
        <div className="card dl-server-card mt">
          <div className="dl-server-info">
            <div className="dl-server-title">服务器地址</div>
            <div className="muted small">安装后，在客户端登录团队账号时填写此地址。</div>
          </div>
          <div className="dl-server-copy">
            <code>{serverUrl}</code>
            <button className="btn-secondary" type="button" onClick={() => void copyServerUrl()}>
              {copiedServer ? '已复制' : '复制'}
            </button>
          </div>
        </div>
      )}

      {status === 'ready' && release && (
        <div className="card dl-notes-card mt">
          <div className="dl-notes-head">
            <h3>更新说明</h3>
            <a
              className="btn-ghost"
              href={release.htmlUrl || releasesPageUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              在 GitHub 查看 ↗
            </a>
          </div>
          <ReleaseNotesContent body={release.body} />
        </div>
      )}
    </section>
  );
}

export function LoginDownloadCard({ state }: { state: ClientReleaseState }) {
  const { status, release, releasesPageUrl, platform, refresh } = state;
  const publishedDate = release ? formatReleaseDate(release.publishedAt) : '';

  const primaryKind: 'macos' | 'windows' = platform === 'windows' ? 'windows' : 'macos';
  const primaryAsset =
    primaryKind === 'windows'
      ? (release?.winExe ?? release?.winMsi ?? null)
      : (release?.macDmg ?? null);
  const altKind: 'macos' | 'windows' = primaryKind === 'windows' ? 'macos' : 'windows';
  const altAsset =
    altKind === 'windows'
      ? (release?.winExe ?? release?.winMsi ?? null)
      : (release?.macDmg ?? null);

  const primarySize = primaryAsset ? formatBytes(primaryAsset.size) : '';
  const primaryLabel =
    primaryKind === 'windows'
      ? primarySize
        ? `下载 Windows 版（${primarySize}）`
        : '下载 Windows 版'
      : primarySize
        ? `下载 macOS 版（${primarySize}）`
        : '下载 macOS 版';
  const altLabel = altKind === 'windows' ? 'Windows 版' : 'macOS 版';

  return (
    <div className="login-download-card">
      <div className="login-download-head">
        <span>桌面客户端</span>
        {status === 'loading' && <small>正在获取最新版本…</small>}
        {status === 'ready' && release && (
          <small>
            {release.tagName}
            {publishedDate ? ` · ${publishedDate}` : ''}
          </small>
        )}
      </div>

      {status === 'loading' && <div className="skel" style={{ height: 36, width: '100%' }} />}

      {(status === 'empty' || status === 'error') && (
        <div className="login-download-body">
          <p className="muted login-download-msg">
            {status === 'empty' ? '尚未发布正式版本。' : '无法获取最新版本。'}
          </p>
          <div className="login-download-fallback-row">
            <a
              className="btn-secondary full"
              href={releasesPageUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              在 GitHub 查看 ↗
            </a>
            {status === 'error' && (
              <button className="btn-ghost" type="button" onClick={() => refresh(true)}>
                重试
              </button>
            )}
          </div>
        </div>
      )}

      {status === 'ready' && release && (
        <div className="login-download-body">
          {primaryAsset ? (
            <a
              className="btn-secondary full"
              href={primaryAsset.downloadUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              <DownloadIcon />
              <span>{primaryLabel}</span>
            </a>
          ) : (
            <a
              className="btn-secondary full"
              href={release.htmlUrl || releasesPageUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              在 GitHub 下载 ↗
            </a>
          )}

          <div className="login-download-links">
            {altAsset ? (
              <a href={altAsset.downloadUrl} target="_blank" rel="noopener noreferrer">
                下载 {altLabel}
              </a>
            ) : (
              <span />
            )}
            <a href={releasesPageUrl} target="_blank" rel="noopener noreferrer">
              全部版本 ↗
            </a>
          </div>

          {release.body && (
            <details className="login-release-notes">
              <summary>更新说明</summary>
              <ReleaseNotesContent body={release.body} />
            </details>
          )}
        </div>
      )}
    </div>
  );
}
