import { ApiError, type HistoryFilter, type HistorySelection, type ProjectRow } from './api';

/** The most dictations one move or delete can take when "everything matching" is selected (server: MaxFilteredBatch). */
export const MAX_FILTERED_BATCH = 500;

/** The filter the page's controls describe; dates are YYYY-MM-DD in the viewer's time zone. */
export interface HistoryControls {
  sourceType: string;
  projectId: string;
  query: string;
  fromDate: string;
  toDate: string;
}

/** Turns the controls into the API filter: whole local days, as RFC 3339 instants. */
export function historyFilter(c: HistoryControls): HistoryFilter {
  const f: HistoryFilter = {};
  if (c.sourceType) f.source_type = c.sourceType;
  if (c.projectId) f.project_id = c.projectId;
  if (c.query.trim()) f.q = c.query.trim();
  if (c.fromDate) f.from = new Date(`${c.fromDate}T00:00:00`).toISOString();
  if (c.toDate) f.to = new Date(`${c.toDate}T23:59:59.999`).toISOString();
  return f;
}

/** "Select all" as clicked: the filter and server time of the list on screen then, and how many matched. */
export interface AllMatching {
  filter: HistoryFilter;
  listedAt: string;
  total: number;
}

/**
 * What a batch action sends. With every match selected it sends the filter frozen when "select all" was clicked,
 * bounded by listed_at (when the server stored each dictation), so a dictation that reached the server after the
 * member looked is never swept in, whatever time it was made.
 */
export function batchSelection(allMatching: AllMatching | null, selected: Iterable<string>): HistorySelection {
  if (!allMatching) return { take_ids: [...selected] };
  return { filter: { ...allMatching.filter, listed_at: allMatching.listedAt } };
}

/** Toggles one row; with shift held, sets every row between the last clicked one and this one to the new state. */
export function toggleRows(
  selected: ReadonlySet<string>,
  pageIds: readonly string[],
  index: number,
  anchor: number | null,
  shift: boolean,
): Set<string> {
  const next = new Set(selected);
  const id = pageIds[index];
  const on = !selected.has(id);
  const [lo, hi] =
    shift && anchor !== null && anchor < pageIds.length ? [Math.min(anchor, index), Math.max(anchor, index)] : [index, index];
  for (let i = lo; i <= hi; i++) {
    if (on) next.add(pageIds[i]);
    else next.delete(pageIds[i]);
  }
  return next;
}

/** Where dictations can be moved: Unassigned, then the projects the member can add to. */
export function moveTargets(projects: readonly ProjectRow[]): ProjectRow[] {
  return projects.filter((p) => p.permission === 'owner' || p.permission === 'write');
}

/** Whether moving into this project puts the work content where other members read it. */
export function othersWillSee(p: Pick<ProjectRow, 'visibility' | 'daily_report_enabled' | 'overview_enabled'>): boolean {
  return p.visibility !== 'private' && (p.daily_report_enabled || p.overview_enabled);
}

/** How many of a failed batch did not go through, or null when the error is not a partial batch failure. */
export function failedCount(err: unknown): number | null {
  if (!(err instanceof ApiError)) return null;
  const ids = err.body.failed_take_ids;
  return Array.isArray(ids) && ids.length > 0 ? ids.length : null;
}

/** The text a row shows: the member's correction, else the polished text, else what was heard. */
export function displayText(v: { corrected_text?: string; polished_text: string; raw_text: string }): string {
  return v.corrected_text || v.polished_text || v.raw_text || '';
}
