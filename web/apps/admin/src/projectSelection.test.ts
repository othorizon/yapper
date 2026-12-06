import { describe, expect, it } from 'vitest';
import { liveSelection } from './projectSelection';

describe('liveSelection', () => {
  const projects = [{ id: 'p1' }, { id: 'p2' }];

  it('keeps a project that is still listed', () => {
    expect(liveSelection('p1', projects, 'inbox')).toBe('p1');
  });

  it('falls back when the selected project was deleted', () => {
    expect(liveSelection('gone', projects, 'inbox')).toBe('inbox');
    expect(liveSelection('gone', projects, '')).toBe('');
  });

  it('always keeps all projects and Unassigned', () => {
    expect(liveSelection('', [], 'inbox')).toBe('');
    expect(liveSelection('inbox', [], '')).toBe('inbox');
  });
});
