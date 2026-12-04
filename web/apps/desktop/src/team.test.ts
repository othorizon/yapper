import { describe, expect, it } from 'vitest';
import type { ItemRow } from './api';
import { bannerPlan, handOffBlock } from './places';
import { canEditTeamResource, canManageTeamShares, teamApi } from './team';

function sampleItem(uid = '01TEST00000000000000000001'): ItemRow {
  return {
    uid,
    project_id: 'inbox',
    project_name: 'Unassigned',
    project_key: 'IN',
    session_id: null,
    session_dir: null,
    path: '/tmp/item.md',
    item_id: 'IN-1',
    kind: 'issue',
    title: 'Sample',
    state: 'new',
    work_to: null,
    work_agent: null,
    severity: null,
    primary_frame: null,
    created: 1700000000,
    updated: 1700000000,
    snippet: null,
    suggested_project: null,
    suggested_confidence: null,
    project_by: null,
    quote: '',
    frame_count: 0,
  };
}

describe('team desktop bridge', () => {
  it('enforces read/write/owner permission helpers', () => {
    expect(canEditTeamResource('owner')).toBe(true);
    expect(canEditTeamResource('write')).toBe(true);
    expect(canEditTeamResource('read')).toBe(false);
    expect(canManageTeamShares('owner')).toBe(true);
    expect(canManageTeamShares('write')).toBe(false);
    expect(canManageTeamShares('read')).toBe(false);
  });

  it('returns default Bailian models in browser mock mode', async () => {
    const st = await teamApi.status();
    expect(st.signed_in).toBe(true);
    expect(st.bootstrap?.models.defaults.asr).toBe('qwen3-asr-flash');
    expect(st.bootstrap?.models.defaults.polish).toBe('deepseek-v4.1-flash');
    expect(st.bootstrap?.models.defaults.vision).toBe('qwen3.6-flash');
    expect(st.bootstrap?.storage.mandatory).toBe(true);
  });

  it('enforces Sync Copy Gate in handOffBlock and surfaces amber retry banner on sync failure', () => {
    const row = sampleItem();
    expect(handOffBlock([row], {})).toEqual({ why: 'syncing' });
    expect(handOffBlock([row], { [row.uid]: { syncStatus: 'syncing' } })).toEqual({ why: 'syncing' });
    expect(handOffBlock([row], { [row.uid]: { syncStatus: 'failed', syncError: 'unreadable' } })).toEqual({
      why: 'sync_failed',
      error: 'unreadable',
    });
    expect(handOffBlock([row], { [row.uid]: { syncStatus: 'synced' } })).toBeNull();

    const failBanner = bannerPlan(row, [], { syncStatus: 'failed', syncError: 'Not a regular file' });
    expect(failBanner?.kind).toBe('sync_failed');
    expect(failBanner?.tone).toBe('warn');
    expect(failBanner?.actions).toEqual(['retry_sync']);
  });
});
