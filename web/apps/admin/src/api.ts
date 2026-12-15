export interface AuthProviders {
  oidc_enabled: boolean;
  oidc_login_url: string;
  dev_local_auth: boolean;
}

export type StructureLevel = 'standard' | 'high';

export interface UserPreferences {
  structure_level: StructureLevel;
}

export interface UserRow {
  id: string;
  oidc_issuer: string;
  oidc_sub: string;
  email: string;
  display_name: string;
  avatar_url: string;
  role: 'admin' | 'member';
  status: 'active' | 'disabled';
  structure_level?: StructureLevel;
  token_limit: number;
  token_used: number;
  asr_seconds_limit: number;
  asr_seconds_used: number;
  created_at: string;
}

export interface TeamMember {
  id: string;
  email: string;
  display_name: string;
  avatar_url: string;
  role: string;
}

export interface ModelOption {
  id: string;
  name: string;
  capabilities: string[];
  default_for?: string[];
}

export interface BootstrapData {
  user: UserRow;
  preferences?: UserPreferences;
  quota: {
    token_limit: number;
    token_used: number;
    token_remaining: number;
    asr_seconds_limit: number;
    asr_seconds_used: number;
    asr_seconds_remaining: number;
  };
  models: {
    provider: string;
    proxy_base_url: string;
    asr_base_url: string;
    polish_base_url?: string;
    defaults: {
      asr: string;
      polish: string;
      structure_high?: string;
      translate: string;
      vision: string;
    };
    available: ModelOption[];
  };
  storage: {
    mode: string;
    mandatory: boolean;
    oss_configured: boolean;
    user_prefix: string;
  };
  mcp: {
    endpoint: string;
  };
}

/** Who can see a project, chosen by its owner. Invitations only count while invite_only. */
export type ProjectVisibility = 'public' | 'invite_only' | 'private';

export interface ProjectRow {
  id: string;
  owner_id: string;
  owner_name: string;
  key: string;
  name: string;
  description: string;
  visibility: ProjectVisibility;
  permission: 'owner' | 'write' | 'read' | 'admin';
  /** The owner's switch for the project daily report. */
  daily_report_enabled: boolean;
  /** The owner's switch for the standing project overview. */
  overview_enabled: boolean;
  open_items: number;
}

export interface ItemRow {
  id: string;
  project_id?: string | null;
  project_name?: string;
  project_key?: string;
  owner_id: string;
  owner_name?: string;
  item_code: string;
  visibility: 'private' | 'shared';
  project_shared?: boolean;
  permission: 'owner' | 'write' | 'read';
  kind: string;
  state: string;
  title: string;
  body_md: string;
  quote: string;
  severity: string;
  version: number;
  updated_at: string;
}

export interface ShareEntry {
  target_user_id: string;
  email: string;
  display_name: string;
  permission: 'read' | 'write';
}

export interface ProjectNoteRow {
  id: string;
  project_id: string;
  author_id?: string | null;
  author_name: string;
  title: string;
  content: string;
  hindsight_doc_id: string;
  can_delete: boolean;
  created_at: string;
  updated_at: string;
}

export interface MCPTokenInfo {
  id: string;
  name: string;
  token_prefix: string;
  last_used_at?: string;
  created_at: string;
}

export interface ProviderSettings {
  provider: string;
  base_url: string;
  has_api_key: boolean;
  default_asr: string;
  default_text: string;
  default_structure_high: string;
  default_vision: string;
  models: ModelOption[];
}

export interface VoiceAssetRow {
  id: string;
  take_id: string;
  user_id: string;
  user_email?: string;
  user_display_name?: string;
  timestamp: string;
  source_type: string;
  audio_path: string;
  audio_file_id?: string | null;
  raw_text: string;
  polished_text: string;
  corrected_text?: string;
  duration_ms: number;
  memory_status: string;
  app_name?: string;
  app_bundle?: string;
  personal_memory_status?: string;
  project_id?: string | null;
  project_name?: string;
  project_memory_status?: string;
  project_summary?: string;
}

/** Narrows the member's own dictation history (GET /api/v1/assets/voice). */
export interface HistoryFilter {
  /** dictation · voice_memo · recording; empty for every type. */
  source_type?: string;
  /** A project id, or `unassigned`; empty for every project. */
  project_id?: string;
  q?: string;
  /** RFC 3339 bounds on when the dictation was made, inclusive. */
  from?: string;
  to?: string;
  /** Batch actions only: the list's server_time; the server leaves out dictations stored after it. */
  listed_at?: string;
}

/** The dictations a batch action applies to: these ids, or everything matching a filter (at most 500). */
export type HistorySelection = { take_ids: string[] } | { filter: HistoryFilter };

export interface UsageLedgerRow {
  id: string;
  user_id?: string | null;
  user_email: string;
  user_display_name: string;
  model: string;
  job_type: string;
  prompt_tokens?: number;
  completion_tokens?: number;
  total_tokens: number;
  asr_seconds: number;
  take_id?: string;
  created_at: string;
}

export interface PagedResponse<T> {
  ok: boolean;
  total: number;
  page: number;
  page_size: number;
  items?: T[];
}

export interface VoiceAssetQuery {
  page?: number;
  page_size?: number;
  user_id?: string;
  project_id?: string;
  source_type?: string;
  personal_memory_status?: string;
  project_memory_status?: string;
  q?: string;
  from?: string;
  to?: string;
}

export interface UsageLedgerQuery {
  page?: number;
  page_size?: number;
  user_id?: string;
  job_type?: string;
  model?: string;
  from?: string;
  to?: string;
}

/** One line of progress. A linked thread joins records the records themselves tie together. */
export interface ProgressEntry {
  kind: 'standalone' | 'linked_thread';
  text: string;
  evidence_reason?: string;
  source_refs: string[];
  author_ids: string[];
  author_names: string[];
  time?: string;
  /** What earlier reports say this progress continues; `text` is today's progress only. */
  history_context?: string;
  /** Earlier report dates (YYYY-MM-DD, ascending) the history comes from. */
  referenced_report_dates?: string[];
}

/** One dictation (its filtered work content) or item the report was built from. */
export interface DetailRecord {
  ref: string;
  type: 'voice' | 'item';
  time: string;
  at: string;
  author_id: string;
  author_name: string;
  text: string;
  app_name?: string;
  item_code?: string;
  state?: string;
}

export interface MemberActivity {
  author_id: string;
  author_name: string;
  records: number;
}

export interface DayReport {
  report_date: string;
  status: 'updating' | 'finalized';
  summary: string;
  highlights: ProgressEntry[];
  content_md: string;
  sections: { records: DetailRecord[]; members: MemberActivity[] };
  /** Earlier report dates this report cites, ascending. */
  referenced_dates: string[];
  generated_at: string;
}

export interface ProjectReports {
  project_id: string;
  project_name: string;
  permission: 'owner' | 'write' | 'read' | 'admin';
  days: DayReport[];
}

export interface DailyReportData {
  start_date: string;
  end_date: string;
  timezone: string;
  project_id?: string;
  member?: string;
  projects: ProjectReports[];
}

export interface ProjectOverviewRow {
  project_id: string;
  project_name: string;
  permission: 'owner' | 'write' | 'read' | 'admin';
  content: string;
  last_refreshed_at?: string;
  last_full_rebuild_at?: string;
  last_refresh_mode?: '' | 'delta' | 'full' | 'clear';
  needs_full_rebuild?: boolean;
  dirty_dates?: string[];
  degraded?: boolean;
  degraded_reason?: '' | 'disabled' | 'unreachable';
  notice?: string;
}

export interface ProjectOverviewData {
  project_id?: string;
  degraded?: boolean;
  degraded_reason?: '' | 'disabled' | 'unreachable';
  notice?: string;
  projects: ProjectOverviewRow[];
}

export interface TeamVocabRow {
  id: string;
  scope: 'team' | 'user';
  term: string;
  term_key: string;
  sounds_like: string[];
  source: 'manual' | 'learned' | 'auto' | 'team';
  state: 'active' | 'suggested';
  hits: number;
  seen: number;
  created_at: string;
  updated_at: string;
}

export interface MemberWord {
  restore_revision?: number;
  term: string;
  source: TeamVocabRow['source'] | 'default' | 'project';
  state: TeamVocabRow['state'] | 'removed' | 'rejected';
  sounds_like?: string[];
  hits?: number;
  seen?: number;
}

export interface ReleaseArtifactPayload {
  arch: string;
  kind: string;
  file: string;
  size: number;
  sha256: string;
  download_url: string;
}

export interface PlatformReleasePayload {
  version: string;
  build: string;
  published_at: string;
  notes?: string | null;
  artifacts: ReleaseArtifactPayload[];
}

export interface LatestReleasesResponse {
  channel: string;
  platforms: {
    macos?: PlatformReleasePayload | null;
    windows?: PlatformReleasePayload | null;
  };
}

export function buildQueryString(params?: Record<string, string | number | undefined | null>): string {
  if (!params) return '';
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null) continue;
    const s = String(v).trim();
    if (s !== '') qs.set(k, s);
  }
  const str = qs.toString();
  return str ? `?${str}` : '';
}

/** An HTTP error from the team server, keeping its code and body. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string,
    readonly body: Record<string, unknown>,
  ) {
    super(message);
    this.name = 'ApiError';
  }
}

/**
 * When a project change would let more people see existing content, the server answers
 * 409 confirm_required with the number of entries affected. Returns that number, or null.
 */
export function confirmRequiredCount(err: unknown): number | null {
  if (!(err instanceof ApiError) || err.code !== 'confirm_required') return null;
  const n = Number(err.body.affected);
  return Number.isFinite(n) ? n : 0;
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'include',
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
    ...init,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new ApiError(data.error || `HTTP ${res.status}`, res.status, String(data.code ?? ''), data);
  }
  return data as T;
}

export const api = {
  providers: () => request<AuthProviders>('/api/v1/auth/providers'),
  devLogin: (email: string, displayName: string) =>
    request<{ ok: boolean; user: UserRow }>('/api/v1/auth/dev-login', {
      method: 'POST',
      body: JSON.stringify({ email, display_name: displayName, web_cookie: true }),
    }),
  logout: () => request<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST', body: '{}' }),
  bootstrap: () => request<BootstrapData>('/api/v1/bootstrap'),
  latestReleases: (channel = 'stable') =>
    request<LatestReleasesResponse>(`/api/v1/releases/latest${buildQueryString({ channel })}`),
  teamMembers: () => request<{ members: TeamMember[] }>('/api/v1/team/members'),

  listProjects: () => request<{ projects: ProjectRow[] }>('/api/v1/projects'),
  createProject: (name: string, key: string, description: string, visibility: ProjectVisibility = 'private') =>
    request<{ project: ProjectRow }>('/api/v1/projects', {
      method: 'POST',
      body: JSON.stringify({ name, key, description, visibility }),
    }),
  /** Owner only. Widening the visibility throws until resent with confirm: true (see confirmRequiredCount). */
  updateProject: (
    id: string,
    patch: {
      name?: string;
      description?: string;
      visibility?: ProjectVisibility;
      daily_report_enabled?: boolean;
      overview_enabled?: boolean;
      confirm?: boolean;
    },
  ) =>
    request<{ project: ProjectRow }>(`/api/v1/projects/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  listProjectShares: (id: string) => request<{ shares: ShareEntry[] }>(`/api/v1/projects/${id}/shares`),
  upsertProjectShare: (id: string, target_user_id: string, permission: 'read' | 'write') =>
    request<{ shares: ShareEntry[] }>(`/api/v1/projects/${id}/shares`, {
      method: 'PUT',
      body: JSON.stringify({ target_user_id, permission }),
    }),
  removeProjectShare: (id: string, targetUserID: string) =>
    request<{ ok: boolean }>(`/api/v1/projects/${id}/shares/${targetUserID}`, { method: 'DELETE' }),
  listProjectNotes: (projectId: string) =>
    request<{ notes: ProjectNoteRow[] }>(`/api/v1/projects/${encodeURIComponent(projectId)}/notes`),
  deleteProjectNote: (projectId: string, noteId: string) =>
    request<{ ok: boolean }>(
      `/api/v1/projects/${encodeURIComponent(projectId)}/notes/${encodeURIComponent(noteId)}`,
      { method: 'DELETE' },
    ),

  listItems: (params?: { scope?: string; project_id?: string }) => {
    const qs = new URLSearchParams();
    if (params?.scope) qs.set('scope', params.scope);
    if (params?.project_id) qs.set('project_id', params.project_id);
    const suffix = qs.toString() ? `?${qs.toString()}` : '';
    return request<{ items: ItemRow[] }>(`/api/v1/items${suffix}`);
  },
  createItem: (payload: { project_id?: string; title: string; kind: string; body_md: string }) =>
    request<{ item: ItemRow }>('/api/v1/items', { method: 'POST', body: JSON.stringify(payload) }),
  updateItem: (id: string, payload: Partial<ItemRow> & { expected_version?: number }) =>
    request<{ item: ItemRow }>(`/api/v1/items/${id}`, { method: 'PATCH', body: JSON.stringify(payload) }),
  setItemsProjectShared: (itemIds: string[], projectShared: boolean) =>
    request<{ ok: boolean; items: ItemRow[] }>('/api/v1/items/project-share', {
      method: 'POST',
      body: JSON.stringify({ item_ids: itemIds, project_shared: projectShared }),
    }),
  listItemShares: (id: string) => request<{ shares: ShareEntry[] }>(`/api/v1/items/${id}/shares`),
  upsertItemShare: (id: string, target_user_id: string, permission: 'read' | 'write') =>
    request<{ shares: ShareEntry[] }>(`/api/v1/items/${id}/shares`, {
      method: 'PUT',
      body: JSON.stringify({ target_user_id, permission }),
    }),
  removeItemShare: (id: string, targetUserID: string) =>
    request<{ ok: boolean }>(`/api/v1/items/${id}/shares/${targetUserID}`, { method: 'DELETE' }),

  myVoiceAssets: (params: HistoryFilter & { page: number; page_size: number }) =>
    request<{ assets: VoiceAssetRow[]; total: number; page: number; page_size: number; server_time: string }>(
      `/api/v1/assets/voice${buildQueryString({ ...params })}`,
    ),
  myVoiceAssetAudioURL: (takeId: string) =>
    request<{ ok: boolean; take_id: string; download_url: string; expires_in_seconds: number }>(
      `/api/v1/assets/voice/${encodeURIComponent(takeId)}/audio-url`,
    ),
  /** Moves the selected dictations into a project, or to Unassigned when projectId is null. */
  moveVoiceAssets: (selection: HistorySelection, projectId: string | null) =>
    request<{ ok: boolean; moved_count: number; failed_take_ids: string[] }>('/api/v1/assets/voice/batch-move', {
      method: 'POST',
      body: JSON.stringify({ ...selection, project_id: projectId }),
    }),
  deleteVoiceAssets: (selection: HistorySelection) =>
    request<{ ok: boolean; deleted_count: number; failed_take_ids: string[] }>('/api/v1/assets/voice/batch-delete', {
      method: 'POST',
      body: JSON.stringify(selection),
    }),

  listMCPTokens: () => request<{ mcp_endpoint: string; tokens: MCPTokenInfo[] }>('/api/v1/auth/mcp-tokens'),
  createMCPToken: (name: string) =>
    request<{ token: string; token_info: MCPTokenInfo; mcp_endpoint: string }>('/api/v1/auth/mcp-tokens', {
      method: 'POST',
      body: JSON.stringify({ name }),
    }),
  revokeMCPToken: (id: string) => request<{ ok: boolean }>(`/api/v1/auth/mcp-tokens/${id}`, { method: 'DELETE' }),

  getPreferences: () => request<{ preferences: UserPreferences }>('/api/v1/me/preferences'),
  updatePreferences: (payload: { structure_level: StructureLevel }) =>
    request<{ preferences: UserPreferences }>('/api/v1/me/preferences', {
      method: 'PATCH',
      body: JSON.stringify(payload),
    }),

  adminListUsers: () => request<{ users: UserRow[] }>('/api/v1/admin/users'),
  adminUpdateUser: (id: string, patch: { role?: string; status?: string; token_limit?: number; asr_seconds_limit?: number }) =>
    request<{ user: UserRow }>(`/api/v1/admin/users/${id}`, { method: 'PATCH', body: JSON.stringify(patch) }),
  adminGetProvider: () => request<{ provider: ProviderSettings }>('/api/v1/admin/provider'),
  adminUpdateProvider: (payload: {
    base_url: string;
    api_key?: string;
    default_asr: string;
    default_text: string;
    default_structure_high: string;
    default_vision: string;
  }) => request<{ provider: ProviderSettings }>('/api/v1/admin/provider', { method: 'PUT', body: JSON.stringify(payload) }),
  adminUsageLedger: (params?: UsageLedgerQuery) =>
    request<{ entries: UsageLedgerRow[]; total: number; page: number; page_size: number }>(
      `/api/v1/admin/usage/ledger${buildQueryString(params as Record<string, string | number | undefined>)}`,
    ),
  adminVoiceAssets: (params?: VoiceAssetQuery) =>
    request<{ assets: VoiceAssetRow[]; total: number; page: number; page_size: number }>(
      `/api/v1/admin/assets/voice${buildQueryString(params as Record<string, string | number | undefined>)}`,
    ),
  adminVoiceAssetAudioURL: (takeId: string) =>
    request<{ ok: boolean; take_id: string; download_url: string; expires_in_seconds: number }>(
      `/api/v1/admin/assets/voice/${encodeURIComponent(takeId)}/audio-url`,
    ),
  adminListProjects: () => request<{ projects: ProjectRow[] }>('/api/v1/admin/projects'),
  adminListProjectNotes: (projectId: string) =>
    request<{ notes: ProjectNoteRow[] }>(`/api/v1/admin/projects/${encodeURIComponent(projectId)}/notes`),
  adminGetDailyReport: (params?: {
    date?: string;
    start_date?: string;
    end_date?: string;
    project_id?: string;
    member?: string;
  }) =>
    request<{ report: DailyReportData }>(
      `/api/v1/admin/reports/daily${buildQueryString(params)}`,
    ),
  adminRefreshDailyReport: (payload?: { date?: string; project_id?: string; member?: string }) =>
    request<{ report: DailyReportData; refreshed_project_ids?: string[] }>('/api/v1/admin/reports/daily/refresh', {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),
  adminGetProjectOverview: (params?: { project_id?: string }) =>
    request<{ overview: ProjectOverviewData }>(
      `/api/v1/admin/reports/overview${buildQueryString(params)}`,
    ),
  adminRefreshProjectOverview: (payload?: { project_id?: string }) =>
    request<{ overview: ProjectOverviewData; refreshed_project_ids?: string[] }>('/api/v1/admin/reports/overview/refresh', {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),

  getDailyReport: (params?: { date?: string; start_date?: string; end_date?: string; project_id?: string; member?: string }) =>
    request<{ report: DailyReportData }>(
      `/api/v1/reports/daily${buildQueryString(params)}`,
    ),
  refreshDailyReport: (payload?: { date?: string; project_id?: string; member?: string }) =>
    request<{ report: DailyReportData }>('/api/v1/reports/daily/refresh', {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),
  getProjectOverview: (params?: { project_id?: string }) =>
    request<{ overview: ProjectOverviewData }>(
      `/api/v1/reports/overview${buildQueryString(params)}`,
    ),
  refreshProjectOverview: (payload?: { project_id?: string }) =>
    request<{ overview: ProjectOverviewData }>('/api/v1/reports/overview/refresh', {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    }),

  memberWords: () => request<{ terms: MemberWord[] }>('/api/v1/vocab/words'),
  changeMemberWords: (userID: string, terms: (MemberWord & { if_revision: number })[]) => request<{ terms: MemberWord[] }>('/api/v1/vocab/words', {
    method: 'PATCH',
    body: JSON.stringify({ user_id: userID, terms }),
  }),

  hiddenTeamWords: () => request<{ terms: Pick<TeamVocabRow, 'id' | 'term'>[] }>('/api/v1/vocab/hidden'),
  restoreTeamWord: (id: string) =>
    request<{ ok: boolean }>(`/api/v1/vocab/hidden/${encodeURIComponent(id)}/restore`, { method: 'POST' }),

  adminListTeamVocab: (params?: { page?: number; page_size?: number; q?: string; source?: string }) =>
    request<{ terms: TeamVocabRow[]; total: number; page: number; page_size: number }>(
      `/api/v1/admin/vocab/team${buildQueryString(params)}`,
    ),
  adminCreateTeamVocab: (payload: { term: string; sounds_like?: string[] }) =>
    request<{ term: TeamVocabRow }>('/api/v1/admin/vocab/team', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  adminUpdateTeamVocab: (id: string, payload: { term?: string; sounds_like?: string[]; state?: string }) =>
    request<{ term: TeamVocabRow }>(`/api/v1/admin/vocab/team/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(payload),
    }),
  adminDeleteTeamVocab: (id: string) =>
    request<{ ok: boolean }>(`/api/v1/admin/vocab/team/${id}`, {
      method: 'DELETE',
    }),
};

export function buildMCPClientConfig(endpoint: string, tokenPlaceholder = '<YOUR_MCP_TOKEN>'): string {
  return JSON.stringify(
    {
      mcpServers: {
        yapper: {
          type: 'http',
          url: endpoint,
          headers: {
            Authorization: `Bearer ${tokenPlaceholder}`,
          },
        },
      },
    },
    null,
    2,
  );
}

export function formatQuotaPercent(used: number, limit: number): number {
  if (limit <= 0) return 0;
  return Math.min(100, Math.round((used / limit) * 100));
}
