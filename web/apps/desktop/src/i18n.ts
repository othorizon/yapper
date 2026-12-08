// The main window's strings (K10): this package's catalogs over @blurt/i18n's common words. The language comes
// from the app (`app_status.lang`, which follows config `lang` / the system); dates and numbers use its locale.
import { createI18n, resolveLang, type CatalogKey, type I18n, type Params, type PluralKey } from '@blurt/i18n';
import EN from './locales/en.json';
import ZH from './locales/zh-Hans.json';
// Settings' words, from the Mac's own (Settings/Dictation/Capture/Speech/Models .strings) under "st.<the Mac's key>"
import SET_EN from './locales/settings.en.json';
import SET_ZH from './locales/settings.zh-Hans.json';

export const CATALOGS = { en: { ...EN, ...SET_EN }, 'zh-Hans': { ...ZH, ...SET_ZH } };
export type DesktopI18nKey = CatalogKey<typeof CATALOGS.en>;
export type DesktopPluralKey = PluralKey<DesktopI18nKey>;

let current: I18n<DesktopI18nKey> = createI18n(CATALOGS, resolveLang(null));

export function setLang(lang: string | null | undefined) {
  current = createI18n(CATALOGS, resolveLang(lang));
  if (typeof document !== 'undefined') document.documentElement.lang = current.lang;
  return current;
}

export const i18n = () => current;
export const t = (key: DesktopI18nKey, p?: Params) => current.t(key, p);
export const tFallback = (key: string, fallback: string, p?: Params) => (current.has(key) ? current.t(key, p) : fallback);
export const plural = (key: DesktopPluralKey, n: number, p?: Params) => current.plural(key, n, p);
/** "3 minutes ago" from epoch seconds or ISO */
export const ago = (v: number | string | null | undefined) => (v == null || v === '' ? '' : current.formatRelative(v));

/** "Needs you: 3 new · 2 to verify" (K3 inbox); "" when nothing needs you. */
export function needsYou(fresh: number, verify: number): string {
  const parts = [fresh ? plural('inbox.part.new', fresh) : '', verify ? plural('inbox.part.verify', verify) : ''].filter(Boolean);
  return parts.length ? t('inbox.needs_you', { parts: parts.join(' · ') }) : '';
}

/** A command error in the UI language: the CLI's machine code at its end (`… [needs_project]`) → `error.<code>`. */
export function errText(e: unknown): string {
  const code = String(e).match(/\[([a-z_]+)\]\s*$/)?.[1] ?? 'unknown';
  const key = `error.${code}`;
  return current.has(key) ? current.t(key) : current.t('error.unknown');
}
