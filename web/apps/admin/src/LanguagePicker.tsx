import type { LangPick } from './i18n';
import { setLangPick, t } from './i18n';

const PICKS: LangPick[] = ['auto', 'en', 'zh-Hans'];

/** The interface language: the browser's, or one the member picks (kept in this browser). */
export function LanguagePicker({ value, onChange }: { value: LangPick; onChange: (pick: LangPick) => void }) {
  return (
    <select
      className="lang-picker"
      aria-label={t('lang.label')}
      value={value}
      onChange={(e) => {
        const pick = e.target.value as LangPick;
        setLangPick(pick);
        onChange(pick);
      }}
    >
      {PICKS.map((p) => (
        <option key={p} value={p}>
          {t(`lang.${p}`)}
        </option>
      ))}
    </select>
  );
}
