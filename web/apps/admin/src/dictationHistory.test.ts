import { describe, expect, it } from 'vitest';
import { ApiError, type ProjectRow } from './api';
import { batchSelection, failedCount, historyFilter, moveTargets, othersWillSee, toggleRows } from './dictationHistory';

describe('historyFilter', () => {
  it('leaves out empty controls', () => {
    expect(historyFilter({ sourceType: '', projectId: '', query: '  ', fromDate: '', toDate: '' })).toEqual({});
  });

  it('covers whole local days', () => {
    const f = historyFilter({ sourceType: 'dictation', projectId: 'unassigned', query: ' 发布 ', fromDate: '2026-11-02', toDate: '2026-11-03' });
    expect(f.source_type).toBe('dictation');
    expect(f.project_id).toBe('unassigned');
    expect(f.q).toBe('发布');
    expect(f.from).toBe(new Date(2026, 10, 2, 0, 0, 0, 0).toISOString());
    expect(f.to).toBe(new Date(2026, 10, 3, 23, 59, 59, 999).toISOString());
  });
});

describe('batchSelection', () => {
  const listedAt = '2026-12-06T10:00:00.123456789Z';

  it('sends the selected ids', () => {
    expect(batchSelection(null, new Set(['a', 'b']))).toEqual({ take_ids: ['a', 'b'] });
  });

  it('sends the frozen filter with the time the list was loaded', () => {
    expect(batchSelection({ filter: { q: 'x', to: '2026-11-03T15:59:59.999Z' }, listedAt, total: 3 }, [])).toEqual({
      filter: { q: 'x', to: '2026-11-03T15:59:59.999Z', listed_at: listedAt },
    });
  });
});

describe('toggleRows', () => {
  const ids = ['a', 'b', 'c', 'd'];

  it('toggles one row', () => {
    expect([...toggleRows(new Set(), ids, 1, null, false)]).toEqual(['b']);
    expect([...toggleRows(new Set(['b']), ids, 1, null, false)]).toEqual([]);
  });

  it('selects a range with shift', () => {
    expect([...toggleRows(new Set(['a']), ids, 3, 0, true)].sort()).toEqual(['a', 'b', 'c', 'd']);
  });

  it('clears a range with shift when the clicked row was selected', () => {
    expect([...toggleRows(new Set(['a', 'b', 'c', 'd']), ids, 1, 3, true)].sort()).toEqual(['a']);
  });

  it('ignores an anchor from a longer page', () => {
    expect([...toggleRows(new Set(), ids, 2, 9, true)]).toEqual(['c']);
  });
});

describe('moveTargets and othersWillSee', () => {
  const p = (id: string, permission: ProjectRow['permission'], extra: Partial<ProjectRow> = {}) =>
    ({
      id,
      permission,
      visibility: 'public',
      daily_report_enabled: false,
      overview_enabled: false,
      ...extra,
    }) as ProjectRow;

  it('lists only projects the member can add to', () => {
    expect(moveTargets([p('o', 'owner'), p('w', 'write'), p('r', 'read')]).map((x) => x.id)).toEqual(['o', 'w']);
  });

  it('warns only when other members read the project report or overview', () => {
    expect(othersWillSee(p('a', 'owner', { daily_report_enabled: true }))).toBe(true);
    expect(othersWillSee(p('b', 'owner', { overview_enabled: true, visibility: 'invite_only' }))).toBe(true);
    expect(othersWillSee(p('c', 'owner', { daily_report_enabled: true, visibility: 'private' }))).toBe(false);
    expect(othersWillSee(p('d', 'owner'))).toBe(false);
  });
});

describe('failedCount', () => {
  it('counts the dictations a batch could not change', () => {
    const err = new ApiError('x', 500, 'batch_move_failed', { failed_take_ids: ['a', 'b'] });
    expect(failedCount(err)).toBe(2);
    expect(failedCount(new ApiError('x', 500, 'batch_move_failed', {}))).toBeNull();
    expect(failedCount(new Error('x'))).toBeNull();
  });
});
