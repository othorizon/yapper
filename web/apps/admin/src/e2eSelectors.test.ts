/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest';
import adminE2ESource from '../../../../tests/e2e/admin_e2e.mjs?raw';

const tsxSources = import.meta.glob('./**/*.tsx', {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>;

function collectDefinedTestIds(sources: Record<string, string>): Set<string> {
  const ids = new Set<string>();
  for (const src of Object.values(sources)) {
    for (const m of src.matchAll(/data-testid="([^"]+)"/g)) {
      ids.add(m[1]);
    }
    for (const block of src.matchAll(/TEST_IDS\b[^=]*=\s*\{([\s\S]*?)\};/g)) {
      for (const m of block[1].matchAll(/:\s*['"]([^'"]+)['"]/g)) {
        ids.add(m[1]);
      }
    }
  }
  return ids;
}

function collectReferencedTestIds(e2eSource: string): string[] {
  const ids = new Set<string>();
  for (const m of e2eSource.matchAll(/getByTestId\(\s*['"]([^'"]+)['"]\s*\)/g)) {
    ids.add(m[1]);
  }
  for (const m of e2eSource.matchAll(/\[data-testid=['"]([^'"]+)['"]\]/g)) {
    ids.add(m[1]);
  }
  return [...ids].sort();
}

const SELECTOR_CALL_WITH_CHINESE =
  /\b(?:getByRole|getByPlaceholder|getByLabel|getByText|getByTitle|locator)\s*\([^)\n]*[\u4e00-\u9fff]/;

function findLocalizedUiSelectors(e2eSource: string): string[] {
  const hits: string[] = [];
  e2eSource.split('\n').forEach((line, idx) => {
    const code = line.replace(/\/\/.*$/, '');
    if (SELECTOR_CALL_WITH_CHINESE.test(code)) {
      hits.push(`tests/e2e/admin_e2e.mjs:${idx + 1}: ${line.trim()}`);
    }
  });
  return hits;
}

describe('admin E2E selector contract', () => {
  it('every data-testid referenced by tests/e2e/admin_e2e.mjs exists in web/apps/admin/src/', () => {
    const defined = collectDefinedTestIds(tsxSources);
    const referenced = collectReferencedTestIds(adminE2ESource);
    expect(referenced.length).toBeGreaterThan(0);

    const missing = referenced.filter((id) => !defined.has(id));
    expect(
      missing,
      `Missing data-testid in web/apps/admin/src/ for tests/e2e/admin_e2e.mjs: ${missing.join(', ')}`,
    ).toEqual([]);
  });

  it('tests/e2e/admin_e2e.mjs does not select UI chrome by localized Chinese copy', () => {
    const hits = findLocalizedUiSelectors(adminE2ESource);
    expect(
      hits,
      'Use stable data-testid attributes + getByTestId(...) instead of localized UI copy in tests/e2e/admin_e2e.mjs',
    ).toEqual([]);
  });
});
