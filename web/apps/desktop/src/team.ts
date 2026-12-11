// Typed bridge to Tauri `team_*` commands (team_auth.rs, team_cloud.rs, team_oss.rs, team_sync.rs).
// Outside Tauri (vite dev / unit tests), provides clean in-memory mock responses.

import { inTauri, invoke, listen } from './api';

export interface TeamModelOption {
  id: string;
  name: string;
  capabilities: string[];
  default_for?: string[];
}

export interface TeamBootstrap {
  user: {
    id: string;
    email: string;
    display_name: string;
    avatar_url: string;
    role: 'admin' | 'member';
    status: string;
  };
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
      translate: string;
      vision: string;
    };
    available: TeamModelOption[];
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

export interface TeamSessionStatus {
  signed_in: boolean;
  restoring?: boolean;
  server_url: string;
  bootstrap: TeamBootstrap | null;
}

export interface TeamProviders {
  oidc_enabled: boolean;
  oidc_login_url: string;
  dev_local_auth: boolean;
}

export interface TeamMember {
  id: string;
  email: string;
  display_name: string;
  avatar_url: string;
  role: string;
}

/** Who can see a project, chosen by its owner. Invitations only count while invite_only. */
export type ProjectVisibility = 'public' | 'invite_only' | 'private';

/** The server's answer to a visibility change: done, or the owner must confirm first. */
export type VisibilityChangeResult =
  | { project: TeamProject; confirm_required?: undefined }
  | { confirm_required: true; affected: number };

export interface TeamProject {
  id: string;
  owner_id: string;
  owner_name: string;
  key: string;
  name: string;
  description: string;
  visibility: ProjectVisibility;
  daily_report_enabled?: boolean;
  overview_enabled?: boolean;
  permission: 'owner' | 'write' | 'read';
  open_items: number;
}

export interface TeamItem {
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

export interface TeamShare {
  target_user_id: string;
  email: string;
  display_name: string;
  permission: 'read' | 'write';
}

export interface TeamMCPToken {
  id: string;
  name: string;
  token_prefix: string;
  last_used_at?: string;
  created_at: string;
}

export interface TeamSyncItemRecord {
  uid: string;
  syncStatus: 'syncing' | 'synced' | 'failed';
  syncError?: string | null;
  cloudVersion?: number | null;
  ownerID: string;
  ownerName: string;
  permission: 'owner' | 'write' | 'read';
  visibility: 'private' | 'shared';
  projectShared?: boolean;
  itemCode: string;
  dirty: boolean;
  sharedWithMe: boolean;
  sharedByMe: boolean;
  canEdit: boolean;
  canManageShares: boolean;
}

export interface TeamSyncSnapshot {
  pulling: boolean;
  lastPullError?: string | null;
  activeCount: number;
  failedCount: number;
  syncedCount: number;
  uploadedFileCount: number;
  sharedWithMeUIDs: string[];
  items: Record<string, TeamSyncItemRecord>;
  projects: Record<string, TeamProject>;
  members: TeamMember[];
}

export const EMPTY_SYNC_SNAPSHOT: TeamSyncSnapshot = {
  pulling: false,
  lastPullError: null,
  activeCount: 0,
  failedCount: 0,
  syncedCount: 0,
  uploadedFileCount: 0,
  sharedWithMeUIDs: [],
  items: {},
  projects: {},
  members: [],
};

const MOCK_BOOT: TeamBootstrap = {
  user: {
    id: '00000000-0000-0000-0000-000000000001',
    email: 'demo@team.local',
    display_name: 'Team Demo',
    avatar_url: '',
    role: 'admin',
    status: 'active',
  },
  quota: {
    token_limit: 50_000_000,
    token_used: 120_000,
    token_remaining: 49_880_000,
    asr_seconds_limit: 360_000,
    asr_seconds_used: 420,
    asr_seconds_remaining: 359_580,
  },
  models: {
    provider: 'dashscope',
    proxy_base_url: 'http://localhost:8080/api/v1/proxy',
    asr_base_url: 'http://localhost:8080/api/v1/asr/transcribe',
    polish_base_url: 'http://localhost:8080/api/v1/dictation/polish',
    defaults: {
      asr: 'qwen3-asr-flash',
      polish: 'deepseek-v4.1-flash',
      translate: 'deepseek-v4.1-flash',
      vision: 'qwen3.6-flash',
    },
    available: [
      { id: 'qwen3-asr-flash', name: 'Qwen3-ASR Flash', capabilities: ['asr'], default_for: ['asr'] },
      { id: 'deepseek-v4.1-flash', name: 'DeepSeek V4.1 Flash', capabilities: ['polish', 'translate'], default_for: ['polish', 'translate'] },
      { id: 'qwen3.6-flash', name: 'Qwen3.6 Flash', capabilities: ['vision'], default_for: ['vision'] },
    ],
  },
  storage: {
    mode: 'presigned',
    mandatory: true,
    oss_configured: true,
    user_prefix: 'users/00000000-0000-0000-0000-000000000001',
  },
  mcp: { endpoint: 'http://localhost:8080/mcp' },
};

export const teamApi = {
  status: async (): Promise<TeamSessionStatus> => {
    if (!inTauri) return { signed_in: true, server_url: 'http://localhost:8080', bootstrap: MOCK_BOOT };
    return invoke<TeamSessionStatus>('team_status');
  },
  providers: async (serverUrl: string): Promise<TeamProviders> => {
    if (!inTauri) return { oidc_enabled: true, oidc_login_url: `${serverUrl}/auth/login`, dev_local_auth: true };
    return invoke<TeamProviders>('team_providers', { serverUrl });
  },
  loginOIDC: async (serverUrl: string): Promise<TeamSessionStatus> => {
    if (!inTauri) return { signed_in: true, server_url: serverUrl, bootstrap: MOCK_BOOT };
    return invoke<TeamSessionStatus>('team_login_oidc', { serverUrl });
  },
  cancelLogin: async (): Promise<void> => {
    if (!inTauri) return;
    await invoke('team_login_cancel');
  },
  loginDev: async (serverUrl: string, email: string, displayName?: string): Promise<TeamSessionStatus> => {
    if (!inTauri) return { signed_in: true, server_url: serverUrl, bootstrap: MOCK_BOOT };
    return invoke<TeamSessionStatus>('team_login_dev', { serverUrl, email, displayName });
  },
  logout: async (): Promise<void> => {
    if (!inTauri) return;
    await invoke('team_logout');
  },
  bootstrap: async (): Promise<TeamBootstrap> => {
    if (!inTauri) return MOCK_BOOT;
    return invoke<TeamBootstrap>('team_bootstrap');
  },
  syncSnapshot: async (): Promise<TeamSyncSnapshot> => {
    if (!inTauri) return EMPTY_SYNC_SNAPSHOT;
    return invoke<TeamSyncSnapshot>('team_sync_snapshot');
  },
  syncNow: async (): Promise<TeamSyncSnapshot> => {
    if (!inTauri) return EMPTY_SYNC_SNAPSHOT;
    return invoke<TeamSyncSnapshot>('team_sync_now');
  },
  syncRetry: async (uid: string): Promise<TeamSyncSnapshot> => {
    if (!inTauri) return EMPTY_SYNC_SNAPSHOT;
    return invoke<TeamSyncSnapshot>('team_sync_retry', { uid });
  },
  syncRetryAll: async (): Promise<TeamSyncSnapshot> => {
    if (!inTauri) return EMPTY_SYNC_SNAPSHOT;
    return invoke<TeamSyncSnapshot>('team_sync_retry_all');
  },
  createCloudProject: async (
    name: string,
    key?: string,
    description?: string,
    visibility: ProjectVisibility = 'private',
  ): Promise<TeamProject> => {
    const r = await invoke<{ project: TeamProject }>('team_sync_create_project', { name, key, description, visibility });
    return r.project;
  },
  /** Owner only. Widening the visibility returns confirm_required until resent with confirm. */
  setCloudProjectVisibility: async (
    id: string,
    visibility: ProjectVisibility,
    confirm = false,
  ): Promise<VisibilityChangeResult> =>
    invoke<VisibilityChangeResult>('team_sync_set_project_visibility', { id, visibility, confirm }),
  /** Owner only. Turns the project daily report on or off. */
  setCloudProjectDailyReport: async (id: string, enabled: boolean): Promise<TeamProject> => {
    const r = await invoke<{ project: TeamProject }>('team_sync_set_project_daily_report', { id, enabled });
    return r.project;
  },
  /** Owner only. Turns the standing project overview on or off. */
  setCloudProjectOverview: async (id: string, enabled: boolean): Promise<TeamProject> => {
    const r = await invoke<{ project: TeamProject }>('team_sync_set_project_overview', { id, enabled });
    return r.project;
  },
  updateCloudProject: async (id: string, name?: string, description?: string): Promise<TeamProject> => {
    const r = await invoke<{ project: TeamProject }>('team_sync_update_project', { id, name, description });
    return r.project;
  },
  deleteCloudProject: async (id: string): Promise<void> => {
    await invoke('team_sync_delete_project', { id });
  },
  setItemsProjectShared: async (uids: string[], projectShared: boolean): Promise<TeamItem[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ items: TeamItem[] }>('team_sync_set_items_project_shared', {
      uids,
      projectShared,
    });
    return r.items ?? [];
  },
  onAuthChanged: (cb: (s: TeamSessionStatus) => void): (() => void) => listen<TeamSessionStatus>('team://auth-changed', cb),
  onSyncChanged: (cb: (s: TeamSyncSnapshot) => void): (() => void) => listen<TeamSyncSnapshot>('team://sync-changed', cb),
  ossSyncNow: async (full = false): Promise<Record<string, unknown>> => {
    if (!inTauri) return { ok: true, uploaded: 0, skipped: 0, mode: 'team-presigned' };
    return invoke<Record<string, unknown>>('team_oss_sync_now', { full });
  },
  ossStatus: async (): Promise<Record<string, unknown>> => {
    if (!inTauri) return { ok: true, synced_files: 0, synced_bytes: 0 };
    return invoke<Record<string, unknown>>('team_oss_status');
  },
  members: async (): Promise<TeamMember[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ members: TeamMember[] }>('team_members_list');
    return r.members ?? [];
  },
  projects: async (): Promise<TeamProject[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ projects: TeamProject[] }>('team_projects_list');
    return r.projects ?? [];
  },
  createProject: async (
    name: string,
    key?: string,
    description?: string,
    visibility: ProjectVisibility = 'private',
  ): Promise<TeamProject> => {
    const r = await invoke<{ project: TeamProject }>('team_projects_create', { name, key, description, visibility });
    return r.project;
  },
  projectShares: async (id: string): Promise<TeamShare[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ shares: TeamShare[] }>('team_project_shares_list', { id });
    return r.shares ?? [];
  },
  setProjectShare: async (id: string, targetUserId: string, permission: 'read' | 'write'): Promise<TeamShare[]> => {
    const r = await invoke<{ shares: TeamShare[] }>('team_project_shares_set', { id, targetUserId, permission });
    return r.shares ?? [];
  },
  removeProjectShare: async (id: string, targetUserId: string): Promise<void> => {
    await invoke('team_project_shares_remove', { id, targetUserId });
  },
  items: async (scope?: 'all' | 'mine' | 'shared', projectId?: string, query?: string): Promise<TeamItem[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ items: TeamItem[] }>('team_items_list', { scope, projectId, query });
    return r.items ?? [];
  },
  createItem: async (payload: { project_id?: string; title: string; kind: string; body_md?: string }): Promise<TeamItem> => {
    const r = await invoke<{ item: TeamItem }>('team_items_create', { payload });
    return r.item;
  },
  updateItem: async (id: string, payload: Record<string, unknown>): Promise<TeamItem> => {
    const r = await invoke<{ item: TeamItem }>('team_items_update', { id, payload });
    return r.item;
  },
  itemShares: async (id: string): Promise<TeamShare[]> => {
    if (!inTauri) return [];
    const r = await invoke<{ shares: TeamShare[] }>('team_item_shares_list', { id });
    return r.shares ?? [];
  },
  setItemShare: async (id: string, targetUserId: string, permission: 'read' | 'write'): Promise<TeamShare[]> => {
    const r = await invoke<{ shares: TeamShare[] }>('team_item_shares_set', { id, targetUserId, permission });
    return r.shares ?? [];
  },
  removeItemShare: async (id: string, targetUserId: string): Promise<void> => {
    await invoke('team_item_shares_remove', { id, targetUserId });
  },
  mcpTokens: async (): Promise<{ mcp_endpoint: string; tokens: TeamMCPToken[] }> => {
    if (!inTauri) return { mcp_endpoint: MOCK_BOOT.mcp.endpoint, tokens: [] };
    return invoke<{ mcp_endpoint: string; tokens: TeamMCPToken[] }>('team_mcp_tokens_list');
  },
  createMCPToken: async (name: string): Promise<{ token: string; token_info: TeamMCPToken; mcp_endpoint: string }> => {
    return invoke<{ token: string; token_info: TeamMCPToken; mcp_endpoint: string }>('team_mcp_tokens_create', { name });
  },
  revokeMCPToken: async (id: string): Promise<void> => {
    await invoke('team_mcp_tokens_revoke', { id });
  },
};

export function canEditTeamResource(permission: 'owner' | 'write' | 'read'): boolean {
  return permission === 'owner' || permission === 'write';
}

export function canManageTeamShares(permission: 'owner' | 'write' | 'read'): boolean {
  return permission === 'owner';
}
