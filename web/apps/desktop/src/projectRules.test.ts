import { describe, expect, it } from 'vitest';
import { appKey } from './projectRules';

describe('appKey', () => {
  it('is the executable\'s lower-case stem, as project_rules.rs keys an app', () => {
    expect(appKey('WeChat.exe')).toBe('wechat');
    expect(appKey('C:\\Program Files\\Tencent\\WeChat\\WeChat.exe')).toBe('wechat');
    expect(appKey('/usr/bin/gnome-terminal-server')).toBe('gnome-terminal-server');
    expect(appKey('cursor')).toBe('cursor');
  });
});
