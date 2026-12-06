import {
  ApiError,
  api,
  type LatestReleasesResponse,
  type PlatformReleasePayload,
  type ReleaseArtifactPayload,
} from './api';

export type ClientPlatform = 'macos' | 'windows' | 'other';

export interface ReleaseAsset {
  name: string;
  arch: string;
  kind: string;
  downloadUrl: string;
  size: number;
  sha256: string;
}

export interface PlatformClientRelease {
  version: string;
  build: string;
  publishedAt: string;
  notes: string;
  primaryAsset: ReleaseAsset | null;
  secondaryAsset: ReleaseAsset | null;
}

export interface ClientRelease {
  channel: string;
  version: string;
  build: string;
  publishedAt: string;
  notes: string;
  macos: PlatformClientRelease | null;
  windows: PlatformClientRelease | null;
}

export interface ReleaseNoteBlock {
  kind: 'heading' | 'list' | 'paragraph';
  text?: string;
  items?: string[];
}

export interface FetchReleaseResult {
  release: ClientRelease | null;
  status: 'ready' | 'empty' | 'error';
  error?: string;
  statusCode?: number;
}

const DEFAULT_CHANNEL = 'stable';
const CACHE_TTL_MS = 60 * 1000;

interface CachedReleaseEntry {
  fetchedAt: number;
  status: 'ready' | 'empty';
  release: ClientRelease | null;
}

const memoryCache = new Map<string, CachedReleaseEntry>();

export function clearReleaseCache(): void {
  memoryCache.clear();
}

export function detectClientPlatform(userAgent?: string, platformHint?: string): ClientPlatform {
  const nav = typeof navigator !== 'undefined' ? navigator : undefined;
  const uaDataPlatform = (nav as (Navigator & { userAgentData?: { platform?: string } }) | undefined)
    ?.userAgentData?.platform;
  const raw = `${platformHint ?? uaDataPlatform ?? nav?.platform ?? ''} ${userAgent ?? nav?.userAgent ?? ''}`.toLowerCase();

  if (/\b(macintosh|mac os x|macos|darwin|macintel|macarm)\b/.test(raw)) {
    return 'macos';
  }
  if (/\b(windows|win32|win64|wow64)\b/.test(raw)) {
    return 'windows';
  }
  return 'other';
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  const kb = bytes / 1024;
  if (kb < 1024) return `${kb.toFixed(0)} KB`;
  const mb = kb / 1024;
  if (mb < 1024) return `${mb.toFixed(1)} MB`;
  return `${(mb / 1024).toFixed(2)} GB`;
}

export function formatReleaseDate(iso: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const y = d.getUTCFullYear();
  const m = String(d.getUTCMonth() + 1).padStart(2, '0');
  const day = String(d.getUTCDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

export function formatVersionLabel(version: string): string {
  const trimmed = version.trim();
  if (!trimmed) return '';
  return /^v/i.test(trimmed) ? trimmed : `v${trimmed}`;
}

function isSafeDownloadUrl(url: string): boolean {
  const trimmed = url.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith('/') && !trimmed.startsWith('//')) return true;
  return /^https?:\/\//i.test(trimmed);
}

function toReleaseAsset(artifact: ReleaseArtifactPayload | undefined): ReleaseAsset | null {
  if (!artifact) return null;
  const name = artifact.file?.trim() ?? '';
  const downloadUrl = artifact.download_url?.trim() ?? '';
  if (!name || !isSafeDownloadUrl(downloadUrl)) return null;
  return {
    name,
    arch: artifact.arch?.trim().toLowerCase() ?? '',
    kind: artifact.kind?.trim().toLowerCase() ?? '',
    downloadUrl,
    size: Number.isFinite(artifact.size) && artifact.size > 0 ? artifact.size : 0,
    sha256: artifact.sha256?.trim() ?? '',
  };
}

function parseMacPlatform(raw: PlatformReleasePayload | null | undefined): PlatformClientRelease | null {
  if (!raw || typeof raw !== 'object') return null;
  const artifacts = Array.isArray(raw.artifacts) ? raw.artifacts : [];
  const dmgs = artifacts.filter((a) => {
    const kind = a.kind?.trim().toLowerCase();
    if (kind) return kind === 'dmg';
    return a.file?.toLowerCase().endsWith('.dmg');
  });

  const picked =
    dmgs.find((a) => a.arch?.trim().toLowerCase() === 'universal') ??
    dmgs.find((a) => a.arch?.trim().toLowerCase() === 'arm64') ??
    dmgs[0];

  const primaryAsset = toReleaseAsset(picked);
  if (!primaryAsset) return null;

  return {
    version: raw.version?.trim() ?? '',
    build: raw.build?.trim() ?? '',
    publishedAt: raw.published_at?.trim() ?? '',
    notes: (raw.notes ?? '').trim(),
    primaryAsset,
    secondaryAsset: null,
  };
}

function parseWindowsPlatform(raw: PlatformReleasePayload | null | undefined): PlatformClientRelease | null {
  if (!raw || typeof raw !== 'object') return null;
  const artifacts = Array.isArray(raw.artifacts) ? raw.artifacts : [];

  const nsisRaw =
    artifacts.find((a) => a.kind?.trim().toLowerCase() === 'nsis') ??
    artifacts.find((a) => a.file?.toLowerCase().endsWith('-setup.exe'));
  const msiRaw =
    artifacts.find((a) => a.kind?.trim().toLowerCase() === 'msi') ??
    artifacts.find((a) => a.file?.toLowerCase().endsWith('.msi'));

  const nsis = toReleaseAsset(nsisRaw);
  const msi = toReleaseAsset(msiRaw);
  const primaryAsset = nsis ?? msi;
  if (!primaryAsset) return null;

  return {
    version: raw.version?.trim() ?? '',
    build: raw.build?.trim() ?? '',
    publishedAt: raw.published_at?.trim() ?? '',
    notes: (raw.notes ?? '').trim(),
    primaryAsset,
    secondaryAsset: nsis && msi ? msi : null,
  };
}

function pickHeadlinePlatform(
  macos: PlatformClientRelease | null,
  windows: PlatformClientRelease | null,
): PlatformClientRelease {
  if (macos && !windows) return macos;
  if (windows && !macos) return windows;
  if (windows!.build && macos!.build && windows!.build > macos!.build) return windows!;
  return macos!;
}

export function parseLatestReleases(raw: LatestReleasesResponse | null | undefined): ClientRelease | null {
  if (!raw || typeof raw !== 'object' || !raw.platforms || typeof raw.platforms !== 'object') {
    return null;
  }

  const macos = parseMacPlatform(raw.platforms.macos);
  const windows = parseWindowsPlatform(raw.platforms.windows);
  if (!macos && !windows) {
    return null;
  }

  const headline = pickHeadlinePlatform(macos, windows);
  const other = headline === macos ? windows : macos;

  return {
    channel: raw.channel?.trim() || DEFAULT_CHANNEL,
    version: headline.version || other?.version || '',
    build: headline.build || other?.build || '',
    publishedAt: headline.publishedAt || other?.publishedAt || '',
    notes: headline.notes || other?.notes || '',
    macos,
    windows,
  };
}

function cleanInlineMarkdown(line: string): string {
  return line
    .replace(/\[([^\]]+)\]\((https?:\/\/[^)]+)\)/g, '$1')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/__([^_]+)__/g, '$1')
    .trim();
}

export function parseReleaseNotes(body: string): ReleaseNoteBlock[] {
  const trimmed = body.trim();
  if (!trimmed) return [];

  const blocks: ReleaseNoteBlock[] = [];
  let currentList: string[] | null = null;

  const flushList = () => {
    if (currentList && currentList.length > 0) {
      blocks.push({ kind: 'list', items: currentList });
    }
    currentList = null;
  };

  for (const rawLine of trimmed.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) {
      flushList();
      continue;
    }

    const headingMatch = line.match(/^#{1,6}\s+(.+)$/);
    if (headingMatch) {
      flushList();
      const text = cleanInlineMarkdown(headingMatch[1]);
      if (text) {
        blocks.push({ kind: 'heading', text });
      }
      continue;
    }

    const bulletMatch = line.match(/^[-*+]\s+(.+)$/);
    if (bulletMatch) {
      const item = cleanInlineMarkdown(bulletMatch[1]);
      if (item) {
        if (!currentList) currentList = [];
        currentList.push(item);
      }
      continue;
    }

    flushList();
    const text = cleanInlineMarkdown(line);
    if (text) {
      blocks.push({ kind: 'paragraph', text });
    }
  }

  flushList();
  return blocks;
}

function readCachedRelease(channel: string, now: number): CachedReleaseEntry | null {
  const entry = memoryCache.get(channel);
  if (!entry) return null;
  if (now - entry.fetchedAt > CACHE_TTL_MS) {
    memoryCache.delete(channel);
    return null;
  }
  return entry;
}

export async function fetchLatestClientRelease(options?: {
  channel?: string;
  force?: boolean;
  fetchLatest?: (channel: string) => Promise<LatestReleasesResponse>;
  now?: number;
}): Promise<FetchReleaseResult> {
  const channel = options?.channel?.trim() || DEFAULT_CHANNEL;
  const now = options?.now ?? Date.now();

  if (!options?.force) {
    const cached = readCachedRelease(channel, now);
    if (cached) {
      return {
        release: cached.release,
        status: cached.status,
      };
    }
  }

  const doFetch = options?.fetchLatest ?? ((ch: string) => api.latestReleases(ch));
  try {
    const payload = await doFetch(channel);
    const release = parseLatestReleases(payload);
    if (!release) {
      memoryCache.set(channel, { fetchedAt: now, status: 'empty', release: null });
      return { release: null, status: 'empty' };
    }
    memoryCache.set(channel, { fetchedAt: now, status: 'ready', release });
    return { release, status: 'ready' };
  } catch (err) {
    return {
      release: null,
      status: 'error',
      error: err instanceof Error ? err.message : String(err),
      statusCode: err instanceof ApiError ? err.status : undefined,
    };
  }
}
