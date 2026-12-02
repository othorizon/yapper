export interface AuthProviders {
  oidc_enabled: boolean;
  oidc_login_url: string;
  dev_local_auth: boolean;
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
    defaults: {
      asr: string;
      polish: string;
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

export interface ProjectRow {
  id: string;
  owner_id: string;
  owner_name: string;
  key: string;
  name: string;
  description: string;
  visibility: 'private' | 'shared';
  permission: 'owner' | 'write' | 'read';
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
  default_vision: string;
  models: ModelOption[];
}

export interface VoiceAssetRow {
  id: string;
  take_id: string;
  user_id: string;
  timestamp: string;
  source_type: string;
  audio_path: string;
  raw_text: string;
  polished_text: string;
  corrected_text?: string;
  duration_ms: number;
  memory_status: string;
}

export interface UsageLedgerRow {
  id: string;
  user_email: string;
  user_display_name: string;
  model: string;
  job_type: string;
  total_tokens: number;
  asr_seconds: number;
  created_at: string;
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
    throw new Error(data.error || `HTTP ${res.status}`);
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
  teamMembers: () => request<{ members: TeamMember[] }>('/api/v1/team/members'),

  listProjects: () => request<{ projects: ProjectRow[] }>('/api/v1/projects'),
  createProject: (name: string, key: string, description: string) =>
    request<{ project: ProjectRow }>('/api/v1/projects', {
      method: 'POST',
      body: JSON.stringify({ name, key, description }),
    }),
  listProjectShares: (id: string) => request<{ shares: ShareEntry[] }>(`/api/v1/projects/${id}/shares`),
  upsertProjectShare: (id: string, target_user_id: string, permission: 'read' | 'write') =>
    request<{ shares: ShareEntry[] }>(`/api/v1/projects/${id}/shares`, {
      method: 'PUT',
      body: JSON.stringify({ target_user_id, permission }),
    }),
  removeProjectShare: (id: string, targetUserID: string) =>
    request<{ ok: boolean }>(`/api/v1/projects/${id}/shares/${targetUserID}`, { method: 'DELETE' }),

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
  listItemShares: (id: string) => request<{ shares: ShareEntry[] }>(`/api/v1/items/${id}/shares`),
  upsertItemShare: (id: string, target_user_id: string, permission: 'read' | 'write') =>
    request<{ shares: ShareEntry[] }>(`/api/v1/items/${id}/shares`, {
      method: 'PUT',
      body: JSON.stringify({ target_user_id, permission }),
    }),
  removeItemShare: (id: string, targetUserID: string) =>
    request<{ ok: boolean }>(`/api/v1/items/${id}/shares/${targetUserID}`, { method: 'DELETE' }),

  listMCPTokens: () => request<{ mcp_endpoint: string; tokens: MCPTokenInfo[] }>('/api/v1/auth/mcp-tokens'),
  createMCPToken: (name: string) =>
    request<{ token: string; token_info: MCPTokenInfo; mcp_endpoint: string }>('/api/v1/auth/mcp-tokens', {
      method: 'POST',
      body: JSON.stringify({ name }),
    }),
  revokeMCPToken: (id: string) => request<{ ok: boolean }>(`/api/v1/auth/mcp-tokens/${id}`, { method: 'DELETE' }),

  adminListUsers: () => request<{ users: UserRow[] }>('/api/v1/admin/users'),
  adminUpdateUser: (id: string, patch: { role?: string; status?: string; token_limit?: number; asr_seconds_limit?: number }) =>
    request<{ user: UserRow }>(`/api/v1/admin/users/${id}`, { method: 'PATCH', body: JSON.stringify(patch) }),
  adminGetProvider: () => request<{ provider: ProviderSettings }>('/api/v1/admin/provider'),
  adminUpdateProvider: (payload: {
    base_url: string;
    api_key?: string;
    default_asr: string;
    default_text: string;
    default_vision: string;
  }) => request<{ provider: ProviderSettings }>('/api/v1/admin/provider', { method: 'PUT', body: JSON.stringify(payload) }),
  adminUsageLedger: () => request<{ entries: UsageLedgerRow[] }>('/api/v1/admin/usage/ledger'),
  adminVoiceAssets: () => request<{ assets: VoiceAssetRow[] }>('/api/v1/admin/assets/voice'),
};

export function buildMCPClientConfig(endpoint: string, tokenPlaceholder = '<YOUR_MCP_TOKEN>'): string {
  return JSON.stringify(
    {
      mcpServers: {
        'blurt-team': {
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
