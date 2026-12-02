import { describe, expect, it } from 'vitest';
import { canEditTeamResource, canManageTeamShares, teamApi } from './team';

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
});
