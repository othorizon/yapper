// Settings → Dictation's Default Project by App (docs/design/hindsight-memory.md §4): config.json
// record.dictation.app_project_bindings, read by the app's project_rules.rs.

/** An app as the project rules know it (`apps::stem` in Rust): "C:\\…\\WeChat.exe" → "wechat". */
export const appKey = (id: string): string => (id.split(/[\\/]/).pop() ?? id).toLowerCase().replace(/\.exe$/, '');
