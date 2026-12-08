// The Team Web Portal's strings (K10): this package's catalogs over @blurt/i18n's common words. The language follows
// the browser unless the member picks one in the sidebar; the pick is kept in this browser only.
import { createI18n, resolveLang, type CatalogKey, type I18n, type Lang, type Params, type PluralKey } from '@blurt/i18n';
import EN from './locales/en.json';
import ZH from './locales/zh-Hans.json';

export const CATALOGS = { en: EN, 'zh-Hans': ZH };
export type AdminI18nKey = CatalogKey<typeof CATALOGS.en>;
export type AdminPluralKey = PluralKey<AdminI18nKey>;

/** 'auto' follows the browser's languages. */
export type LangPick = 'auto' | Lang;

const STORAGE_KEY = 'yapper.portal.lang';

export function savedLangPick(): LangPick {
  try {
    const v = localStorage.getItem(STORAGE_KEY);
    return v === 'en' || v === 'zh-Hans' ? v : 'auto';
  } catch {
    return 'auto';
  }
}

let current: I18n<AdminI18nKey> = createI18n(CATALOGS, resolveLang(savedLangPick() === 'auto' ? null : savedLangPick()));

/** Switches the interface language and remembers the pick in this browser. Callers re-render afterwards. */
export function setLangPick(pick: LangPick): I18n<AdminI18nKey> {
  try {
    if (pick === 'auto') localStorage.removeItem(STORAGE_KEY);
    else localStorage.setItem(STORAGE_KEY, pick);
  } catch {
    /* storage blocked: the pick lasts until reload */
  }
  current = createI18n(CATALOGS, resolveLang(pick === 'auto' ? null : pick));
  if (typeof document !== 'undefined') document.documentElement.lang = current.lang;
  return current;
}

if (typeof document !== 'undefined') document.documentElement.lang = current.lang;

export const i18n = () => current;
export const t = (key: AdminI18nKey, p?: Params) => current.t(key, p);
export const plural = (key: AdminPluralKey, n: number, p?: Params) => current.plural(key, n, p);
/** A date and time in the interface language: "6 Dec 2026, 14:49" / "2026年12月6日 14:49". */
export const formatDateTime = (v: string | number | Date) =>
  current.formatDate(v, { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
