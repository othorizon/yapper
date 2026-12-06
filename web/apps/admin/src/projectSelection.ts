/**
 * A selected project that is no longer listed (deleted, or no longer visible to
 * this member) gives way to `fallback`: Unassigned ('inbox') in the item list, all
 * projects ('') in the report filter. '' and 'inbox' are always kept.
 */
export function liveSelection(selected: string, projects: { id: string }[], fallback: string): string {
  if (!selected || selected === 'inbox') return selected;
  return projects.some((p) => p.id === selected) ? selected : fallback;
}
