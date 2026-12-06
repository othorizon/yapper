import { checkCatalogs, createI18n } from '@blurt/i18n';
import { describe, expect, it } from 'vitest';
import { CATALOGS } from './i18n';

describe('portal catalogs', () => {
  it('have the same keys in both languages', () => {
    expect(checkCatalogs(CATALOGS.en, CATALOGS['zh-Hans'])).toEqual([]);
  });

  it('name what the history lists, by type', () => {
    const en = createI18n(CATALOGS, 'en', { region: '' });
    const zh = createI18n(CATALOGS, 'zh-Hans', { region: '' });
    expect(en.t('history.delete_confirm.title', { count: en.plural('history.count.voice_memo', 1) })).toBe('Delete 1 voice note?');
    expect(en.t('history.delete_confirm.title', { count: en.plural('history.count.all', 3) })).toBe('Delete 3 entries?');
    expect(zh.t('history.move_confirm.title', { count: zh.plural('history.count.dictation', 3), project: 'Gateway' })).toBe(
      '将 3 条听写移到「Gateway」？',
    );
    expect(zh.t('history.error.move_failed', { count: zh.plural('history.count.recording', 2) })).toBe('2 条录屏未能移动。请重试。');
  });
});
