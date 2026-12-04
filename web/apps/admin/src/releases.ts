export type ClientPlatform = 'macos' | 'windows' | 'other';

export interface ReleaseAsset {
  name: string;
  downloadUrl: string;
  size: number;
  sha256Url: string | null;
}

export interface ClientRelease {
  tagName: string;
  name: string;
  publishedAt: string;
  htmlUrl: string;
  body: string;
  macDmg: ReleaseAsset | null;
  winExe: ReleaseAsset | null;
  winMsi: ReleaseAsset | null;
}

export interface ReleaseNoteBlock {
  kind: 'heading' | 'list' | 'paragraph';
  text?: string;
  items?: string[];
}

export interface GitHubReleaseAssetPayload {
  name: string;
  browser_download_url: string;
  size: number;
}

export interface GitHubReleasePayload {
  tag_name: string;
  name?: string | null;
  published_at?: string | null;
  html_url?: string | null;
  body?: string | null;
  assets?: GitHubReleaseAssetPayload[];
}

export interface FetchReleaseResult {
  release: ClientRelease | null;
  status: 'ready' | 'empty' | 'error';
  releasesPageUrl: string;
  error?: string;
}

const DEFAULT_GITHUB_REPO = 'othorizon/yapper';
const CACHE_TTL_MS = 10 * 60 * 1000;
const CACHE_KEY_PREFIX = 'yapper_latest_release_v1:';

interface CachedReleaseEntry {
  fetchedAt: number;
  status: 'ready' | 'empty';
  release: ClientRelease | null;
}

export function getReleaseRepo(): string {
  const env = (import.meta as ImportMeta & { env?: Record<string, string | undefined> }).env;
  const configured = env?.VITE_GITHUB_RELEASE_REPO?.trim();
  return configured || DEFAULT_GITHUB_REPO;
}

export function getReleasesPageUrl(repo = getReleaseRepo()): string {
  return `https://github.com/${repo}/releases`;
}

export function getLatestReleaseApiUrl(repo = getReleaseRepo()): string {
  return `https://api.github.com/repos/${repo}/releases/latest`;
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

function toReleaseAsset(
  asset: GitHubReleaseAssetPayload | undefined,
  shaMap: Map<string, string>,
): ReleaseAsset | null {
  if (!asset) return null;
  return {
    name: asset.name,
    downloadUrl: asset.browser_download_url,
    size: asset.size,
    sha256Url: shaMap.get(`${asset.name}.sha256`.toLowerCase()) ?? null,
  };
}

export function parseGitHubRelease(raw: GitHubReleasePayload, repo = getReleaseRepo()): ClientRelease {
  const assets = Array.isArray(raw.assets) ? raw.assets : [];
  const shaMap = new Map<string, string>();
  for (const a of assets) {
    if (a.name.toLowerCase().endsWith('.sha256')) {
      shaMap.set(a.name.toLowerCase(), a.browser_download_url);
    }
  }

  const dmgAssets = assets.filter((a) => a.name.toLowerCase().endsWith('.dmg'));
  const macDmgRaw =
    dmgAssets.find((a) => a.name.toLowerCase().includes('universal')) ?? dmgAssets[0];

  const exeAssets = assets.filter((a) => a.name.toLowerCase().endsWith('.exe'));
  const winExeRaw =
    exeAssets.find((a) => a.name.toLowerCase().includes('setup')) ?? exeAssets[0];

  const msiAssets = assets.filter((a) => a.name.toLowerCase().endsWith('.msi'));
  const winMsiRaw = msiAssets[0];

  return {
    tagName: raw.tag_name,
    name: raw.name?.trim() || raw.tag_name,
    publishedAt: raw.published_at ?? '',
    htmlUrl: raw.html_url?.trim() || `${getReleasesPageUrl(repo)}/tag/${encodeURIComponent(raw.tag_name)}`,
    body: (raw.body ?? '').trim(),
    macDmg: toReleaseAsset(macDmgRaw, shaMap),
    winExe: toReleaseAsset(winExeRaw, shaMap),
    winMsi: toReleaseAsset(winMsiRaw, shaMap),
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

function readCachedRelease(repo: string, now: number): CachedReleaseEntry | null {
  try {
    if (typeof sessionStorage === 'undefined') return null;
    const raw = sessionStorage.getItem(`${CACHE_KEY_PREFIX}${repo}`);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as CachedReleaseEntry;
    if (!parsed || typeof parsed.fetchedAt !== 'number') return null;
    if (now - parsed.fetchedAt > CACHE_TTL_MS) return null;
    return parsed;
  } catch {
    return null;
  }
}

function writeCachedRelease(repo: string, entry: CachedReleaseEntry): void {
  try {
    if (typeof sessionStorage === 'undefined') return;
    sessionStorage.setItem(`${CACHE_KEY_PREFIX}${repo}`, JSON.stringify(entry));
  } catch {
    // Ignore storage quota or private browsing errors.
  }
}

export async function fetchLatestClientRelease(options?: {
  force?: boolean;
  repo?: string;
  fetchImpl?: typeof fetch;
  now?: number;
}): Promise<FetchReleaseResult> {
  const repo = options?.repo ?? getReleaseRepo();
  const releasesPageUrl = getReleasesPageUrl(repo);
  const now = options?.now ?? Date.now();

  if (!options?.force) {
    const cached = readCachedRelease(repo, now);
    if (cached) {
      return {
        release: cached.release,
        status: cached.status,
        releasesPageUrl,
      };
    }
  }

  const doFetch = options?.fetchImpl ?? fetch;
  try {
    const res = await doFetch(getLatestReleaseApiUrl(repo), {
      headers: { Accept: 'application/vnd.github+json' },
    });

    if (res.status === 404) {
      writeCachedRelease(repo, { fetchedAt: now, status: 'empty', release: null });
      return { release: null, status: 'empty', releasesPageUrl };
    }

    if (!res.ok) {
      return {
        release: null,
        status: 'error',
        releasesPageUrl,
        error: `HTTP ${res.status}`,
      };
    }

    const payload = (await res.json()) as GitHubReleasePayload;
    if (!payload || !payload.tag_name) {
      return { release: null, status: 'empty', releasesPageUrl };
    }

    const release = parseGitHubRelease(payload, repo);
    writeCachedRelease(repo, { fetchedAt: now, status: 'ready', release });
    return { release, status: 'ready', releasesPageUrl };
  } catch (err) {
    return {
      release: null,
      status: 'error',
      releasesPageUrl,
      error: err instanceof Error ? err.message : String(err),
    };
  }
}
