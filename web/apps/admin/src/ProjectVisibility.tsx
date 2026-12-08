import { useState } from 'react';
import { api, confirmRequiredCount, type ProjectRow, type ProjectVisibility } from './api';
import { plural, t } from './i18n';

export const VISIBILITY_VALUES: readonly ProjectVisibility[] = ['public', 'invite_only', 'private'];

const VISIBILITY_CHOICE_TEST_IDS: Record<ProjectVisibility, string> = {
  public: 'visibility-choice-public',
  invite_only: 'visibility-choice-invite_only',
  private: 'visibility-choice-private',
};

export function visibilityLabel(v: ProjectVisibility): string {
  return VISIBILITY_VALUES.includes(v) ? t(`visibility.${v}`) : v;
}

export function visibilityDetail(v: ProjectVisibility): string {
  return VISIBILITY_VALUES.includes(v) ? t(`visibility.${v}.detail`) : '';
}

/**
 * The owner's visibility choice for one project. Widening it (private → invite-only or
 * public, invite-only → public) first shows how many entries more people would see.
 */
export function ProjectVisibilityPicker({ project, onChanged }: { project: ProjectRow; onChanged: () => Promise<void> }) {
  const [pending, setPending] = useState<{ to: ProjectVisibility; affected: number } | null>(null);
  const [error, setError] = useState('');

  async function change(to: ProjectVisibility, confirm = false) {
    setError('');
    try {
      await api.updateProject(project.id, confirm ? { visibility: to, confirm: true } : { visibility: to });
      setPending(null);
      await onChanged();
    } catch (err) {
      const affected = confirmRequiredCount(err);
      if (affected === null) {
        setError(err instanceof Error ? err.message : String(err));
      } else if (affected === 0) {
        await change(to, true);
      } else {
        setPending({ to, affected });
      }
    }
  }

  return (
    <div className="visibility-choices">
      <div className="card-label">{t('visibility.label')}</div>
      {VISIBILITY_VALUES.map((value) => (
        <label key={value} className="visibility-choice" data-testid={VISIBILITY_CHOICE_TEST_IDS[value]}>
          <input
            type="radio"
            name={`visibility-${project.id}`}
            checked={project.visibility === value}
            disabled={pending !== null}
            onChange={() => void change(value)}
          />
          <span>
            <strong>{visibilityLabel(value)}</strong> <span className="muted small">{visibilityDetail(value)}</span>
          </span>
        </label>
      ))}
      {pending && (
        <div className="confirm-box" data-testid="visibility-confirm-box">
          <strong>{t('visibility.confirm.title', { name: project.name })}</strong>
          <p className="muted small">{plural('visibility.confirm.body', pending.affected)}</p>
          <div className="inline-form">
            <button className="btn-secondary" onClick={() => setPending(null)}>
              {t('common_ui.cancel')}
            </button>
            <button className="btn-primary" data-testid="visibility-confirm-ok" onClick={() => void change(pending.to, true)}>
              {t('visibility.confirm.ok')}
            </button>
          </div>
        </div>
      )}
      {error && <div className="alert-error">{error}</div>}
    </div>
  );
}

/** The owner's switch for the project daily report (any visibility). */
export function ProjectDailyReportSwitch({ project, onChanged }: { project: ProjectRow; onChanged: () => Promise<void> }) {
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  async function toggle(on: boolean) {
    setSaving(true);
    setError('');
    try {
      await api.updateProject(project.id, { daily_report_enabled: on });
      await onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="visibility-choices">
      <label className="visibility-choice">
        <input
          type="checkbox"
          data-testid="daily-report-toggle"
          checked={project.daily_report_enabled}
          disabled={saving}
          onChange={(e) => void toggle(e.target.checked)}
        />
        <span>
          <strong>{t('visibility.daily_report')}</strong> <span className="muted small">{t('visibility.daily_report.detail')}</span>
        </span>
      </label>
      {error && <div className="alert-error">{error}</div>}
    </div>
  );
}

/** The owner's switch for the standing project overview (any visibility). */
export function ProjectOverviewSwitch({ project, onChanged }: { project: ProjectRow; onChanged: () => Promise<void> }) {
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  async function toggle(on: boolean) {
    setSaving(true);
    setError('');
    try {
      await api.updateProject(project.id, { overview_enabled: on });
      await onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="visibility-choices">
      <label className="visibility-choice">
        <input
          type="checkbox"
          data-testid="overview-toggle"
          checked={project.overview_enabled}
          disabled={saving}
          onChange={(e) => void toggle(e.target.checked)}
        />
        <span>
          <strong>{t('visibility.overview')}</strong> <span className="muted small">{t('visibility.overview.detail')}</span>
        </span>
      </label>
      {error && <div className="alert-error">{error}</div>}
    </div>
  );
}
