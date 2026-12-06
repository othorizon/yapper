import { useState } from 'react';
import { api, confirmRequiredCount, type ProjectRow, type ProjectVisibility } from './api';

export const VISIBILITY_OPTIONS: { value: ProjectVisibility; label: string; detail: string }[] = [
  { value: 'public', label: '公开', detail: '团队所有成员都可以查看和编辑。' },
  { value: 'invite_only', label: '邀请制', detail: '只有你邀请的成员可以查看或编辑。' },
  { value: 'private', label: '私有', detail: '只有你可以查看。' },
];

export function visibilityLabel(v: ProjectVisibility): string {
  return VISIBILITY_OPTIONS.find((o) => o.value === v)?.label ?? v;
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
      <div className="card-label">可见性</div>
      {VISIBILITY_OPTIONS.map((o) => (
        <label key={o.value} className="visibility-choice">
          <input
            type="radio"
            name={`visibility-${project.id}`}
            checked={project.visibility === o.value}
            disabled={pending !== null}
            onChange={() => void change(o.value)}
          />
          <span>
            <strong>{o.label}</strong> <span className="muted small">{o.detail}</span>
          </span>
        </label>
      ))}
      {pending && (
        <div className="confirm-box">
          <strong>要更改「{project.name}」的可见性吗？</strong>
          <p className="muted small">已有 {pending.affected} 条内容将对更多人可见。</p>
          <div className="inline-form">
            <button className="btn-secondary" onClick={() => setPending(null)}>
              取消
            </button>
            <button className="btn-primary" onClick={() => void change(pending.to, true)}>
              更改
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
          checked={project.daily_report_enabled}
          disabled={saving}
          onChange={(e) => void toggle(e.target.checked)}
        />
        <span>
          <strong>项目日报</strong> <span className="muted small">每天整理该项目的听写和事项。</span>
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
          checked={project.overview_enabled}
          disabled={saving}
          onChange={(e) => void toggle(e.target.checked)}
        />
        <span>
          <strong>项目全景</strong> <span className="muted small">持续整理项目的进展、决策和风险。</span>
        </span>
      </label>
      {error && <div className="alert-error">{error}</div>}
    </div>
  );
}
