//! Word-list edits on the member API's document (also used by the local test harness).
//! The server selects active words for cloud recognition and polish.

use serde_json::{json, Value};

/// The file's format (dictation_vocab.py SCHEMA).
pub const SCHEMA: i64 = 2;
/// Maximum number of unreviewed suggested terms kept (newest first).
pub const MAX_SUGGESTIONS: usize = 20;

fn terms_mut(doc: &mut Value) -> &mut Vec<Value> {
    if !doc.is_object() {
        *doc = json!({});
    }
    if doc.get("schema").is_none() {
        doc["schema"] = json!(SCHEMA);
    }
    if !doc["terms"].is_array() {
        doc["terms"] = json!([]);
    }
    doc["terms"].as_array_mut().unwrap()
}

fn same(a: &str, b: &str) -> bool {
    normalize_term_key(a) == normalize_term_key(b)
}

/// The terms in use: active ones (a term without a state is active, as the script reads it).
pub fn active(doc: &Value) -> Vec<Value> {
    doc["terms"]
        .as_array()
        .map(|a| a.iter().filter(|t| t["state"].as_str().unwrap_or("active") == "active").cloned().collect())
        .unwrap_or_default()
}

/// Keeps all non-suggested entries and only the latest `MAX_SUGGESTIONS` suggested entries.
pub fn prune_suggestions(doc: &mut Value) -> bool {
    let terms = terms_mut(doc);
    let mut suggested: Vec<(usize, String)> = terms
        .iter()
        .enumerate()
        .filter(|(_, t)| t["state"].as_str() == Some("suggested"))
        .map(|(i, t)| (i, t["added"].as_str().unwrap_or("").to_string()))
        .collect();
    if suggested.len() <= MAX_SUGGESTIONS {
        return false;
    }
    suggested.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| b.0.cmp(&a.0)));
    let keep: std::collections::HashSet<usize> =
        suggested.into_iter().take(MAX_SUGGESTIONS).map(|(i, _)| i).collect();
    let mut idx = 0usize;
    terms.retain(|t| {
        let cur = idx;
        idx += 1;
        t["state"].as_str() != Some("suggested") || keep.contains(&cur)
    });
    true
}

/// Every term but the removed and rejected ones, for the list (suggestions included, newest-first and capped at `MAX_SUGGESTIONS`).
pub fn listed(doc: &Value) -> Vec<Value> {
    let Some(arr) = doc["terms"].as_array() else {
        return Vec::new();
    };
    let mut non_sug = Vec::new();
    let mut sug: Vec<(usize, String, Value)> = Vec::new();
    for (i, t) in arr.iter().enumerate() {
        match t["state"].as_str() {
            Some("removed" | "rejected") => continue,
            Some("suggested") => sug.push((i, t["added"].as_str().unwrap_or("").to_string(), t.clone())),
            _ => non_sug.push(t.clone()),
        }
    }
    sug.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| b.0.cmp(&a.0)));
    sug.truncate(MAX_SUGGESTIONS);
    non_sug.extend(sug.into_iter().map(|(_, _, v)| v));
    non_sug
}

/// Add `term` (typed by the user: active at once; "a, b, c" adds each). One already there comes back active.
/// → how many were added or brought back.
pub fn add(doc: &mut Value, typed: &str, now: &str) -> usize {
    let mut n = 0;
    for term in typed.split([',', '，', '、', '\n']).map(str::trim).filter(|t| !t.is_empty()) {
        let terms = terms_mut(doc);
        if let Some(t) = terms.iter_mut().find(|t| same(t["term"].as_str().unwrap_or(""), term)) {
            if t["state"].as_str() != Some("active") {
                t["state"] = json!("active");
                n += 1;
            }
            continue;
        }
        terms.push(json!({"term": term, "sounds_like": [], "source": "manual", "state": "active", "added": now, "hits": 0, "seen": 0}));
        n += 1;
    }
    n
}

/// Remove `term`: kept as removed (so it isn't suggested again). → whether it was there.
pub fn remove(doc: &mut Value, term: &str) -> bool {
    set_state(doc, term, "removed")
}

/// A suggested term accepted (active) or turned down (rejected), or one removed brought back (Undo).
pub fn set_state(doc: &mut Value, term: &str, state: &str) -> bool {
    match terms_mut(doc).iter_mut().find(|t| same(t["term"].as_str().unwrap_or(""), term)) {
        Some(t) => {
            t["state"] = json!(state);
            true
        }
        None => false,
    }
}

/// Rename `from` to `to` (its sounds-like and hits stay). False when `from` isn't there or `to` is another term.
pub fn rename(doc: &mut Value, from: &str, to: &str) -> bool {
    let to = to.trim();
    if to.is_empty() {
        return false;
    }
    let terms = terms_mut(doc);
    if !same(from, to) && terms.iter().any(|t| same(t["term"].as_str().unwrap_or(""), to) && t["state"].as_str() != Some("removed")) {
        return false;
    }
    if !terms.iter().any(|t| same(t["term"].as_str().unwrap_or(""), from)) {
        return false;
    }
    if !same(from,to) {
        terms.retain(|t| !same(t["term"].as_str().unwrap_or(""), to));
    }
    match terms.iter_mut().find(|t| same(t["term"].as_str().unwrap_or(""), from)) {
        Some(t) => {
            t["term"] = json!(to);
            true
        }
        None => false,
    }
}

/// Normalizes a term key matching server `vocab.NormalizeTermKey` (lowercase, strips whitespace, `-`, `_`).
pub fn normalize_term_key(term: &str) -> String {
    term.trim()
        .to_lowercase()
        .chars()
        .filter(|c| !c.is_whitespace() && *c != '-' && *c != '_')
        .collect()
}

fn merge_sounds_like(a: &[String], b: &[String]) -> Vec<String> {
    let mut seen = std::collections::HashSet::new();
    let mut out = Vec::new();
    for s in a.iter().chain(b.iter()) {
        let t = s.trim();
        if t.is_empty() {
            continue;
        }
        let k = t.to_lowercase();
        if seen.insert(k) {
            out.push(t.to_string());
            if out.len() >= 8 {
                break;
            }
        }
    }
    out
}

fn str_vec(v: &Value) -> Vec<String> {
    v.as_array()
        .map(|a| a.iter().filter_map(Value::as_str).map(String::from).collect())
        .unwrap_or_default()
}

/// All local terms (including `removed` and `rejected` tombstones) serialized for `POST /api/v1/vocab/sync`.
pub fn payload_for_sync(doc: &Value) -> Vec<Value> {
    doc["terms"]
        .as_array()
        .map(|arr| {
            arr.iter()
                .filter_map(|t| {
                    let term = t["term"].as_str()?.trim();
                    if term.is_empty() {
                        return None;
                    }
                    Some(json!({
                        "term": term,
                        "sounds_like": str_vec(&t["sounds_like"]),
                        "source": t["source"].as_str().unwrap_or("manual"),
                        "state": t["state"].as_str().unwrap_or("active"),
                        "hits": t["hits"].as_i64().unwrap_or(0),
                        "seen": t["seen"].as_i64().unwrap_or(0),
                        "restore_revision": t["restore_revision"].as_i64().unwrap_or(0),
                    }))
                })
                .collect()
        })
        .unwrap_or_default()
}

/// Conflict-free merge of server `/api/v1/vocab/sync` response into local `vocabulary.json`:
/// 1. A web restore supersedes tombstones from before its revision. Later removals still win.
/// 2. Local `manual` / `learned` terms retain identity and priority over `auto` / `team`.
/// 3. `sounds_like` merges as a deduplicated union (max 8) and `hits` takes the max.
/// 4. Local `project` and `default` terms are preserved untouched.
pub fn merge_cloud_sync(doc: &mut Value, server_terms: &[Value], server_overrides: &[Value], now: &str) -> bool {
    let terms = terms_mut(doc);
    let mut changed = false;

    // 1. Apply server tombstones so removals from another device propagate locally.
    let mut tombstoned = std::collections::HashSet::<String>::new();
    for ov in server_overrides {
        let state = ov["state"].as_str().unwrap_or("");
        if state != "removed" && state != "rejected" {
            continue;
        }
        let key = ov["term_key"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| normalize_term_key(ov["term"].as_str().unwrap_or("")));
        if key.is_empty() {
            continue;
        }
        tombstoned.insert(key.clone());
        if let Some(existing) = terms.iter_mut().find(|t| normalize_term_key(t["term"].as_str().unwrap_or("")) == key) {
            if existing["state"].as_str() != Some(state) {
                existing["state"] = json!(state);
                changed = true;
            }
        } else if let Some(term_str) = ov["term"].as_str().map(str::trim).filter(|s| !s.is_empty()) {
            terms.push(json!({
                "term": term_str,
                "sounds_like": str_vec(&ov["extra_sounds_like"]),
                "source": "auto",
                "state": state,
                "added": now,
                "hits": ov["hits"].as_i64().unwrap_or(0),
                "seen": 0,
            }));
            changed = true;
        }
    }

    // Track server active cloud keys (`auto` / `team`) so removed server team terms get dropped locally.
    let mut server_cloud_keys = std::collections::HashSet::<String>::new();
    for st in server_terms {
        let term = st["term"].as_str().unwrap_or("").trim();
        let key = st["term_key"]
            .as_str()
            .filter(|s| !s.is_empty())
            .map(String::from)
            .unwrap_or_else(|| normalize_term_key(term));
        if term.is_empty() || key.is_empty() {
            continue;
        }
        let srv_source = if st["scope"].as_str() == Some("team") {
            "team"
        } else {
            st["source"].as_str().unwrap_or("auto")
        };
        let revision = st["restore_revision"].as_i64().unwrap_or(0);
        if srv_source == "auto" || srv_source == "team" {
            server_cloud_keys.insert(key.clone());
        }
        if tombstoned.contains(&key) {
            continue;
        }
        let srv_state = st["state"].as_str().unwrap_or("active");
        let srv_sl = str_vec(&st["sounds_like"]);
        let srv_hits = st["hits"].as_i64().unwrap_or(0);
        let srv_seen = st["seen"].as_i64().unwrap_or(1);

        if let Some(existing) = terms.iter_mut().find(|t| normalize_term_key(t["term"].as_str().unwrap_or("")) == key) {
            if revision > existing["restore_revision"].as_i64().unwrap_or(0) {
                existing["restore_revision"] = json!(revision);
                let personal = matches!(existing["source"].as_str(), Some("manual" | "learned"));
                if existing["state"].as_str() != Some("active") || !personal {
                    existing["term"] = json!(term);
                    existing["source"] = json!(srv_source);
                    existing["state"] = json!(srv_state);
                }
                changed = true;
            }
            if matches!(existing["state"].as_str(), Some("removed" | "rejected")) {
                continue;
            }
            let cur_sl = str_vec(&existing["sounds_like"]);
            let merged_sl = merge_sounds_like(&cur_sl, &srv_sl);
            if merged_sl != cur_sl {
                existing["sounds_like"] = json!(merged_sl);
                changed = true;
            }
            let cur_hits = existing["hits"].as_i64().unwrap_or(0);
            if srv_hits > cur_hits {
                existing["hits"] = json!(srv_hits);
                changed = true;
            }
            let cur_seen = existing["seen"].as_i64().unwrap_or(0);
            if srv_seen > cur_seen {
                existing["seen"] = json!(srv_seen);
                changed = true;
            }
            // Keep manual/learned priority; promote auto/team suggestion to active if server activated it.
            let cur_src = existing["source"].as_str().unwrap_or("manual");
            if (cur_src == "auto" || cur_src == "team") && existing["state"].as_str() == Some("suggested") && srv_state == "active" {
                existing["state"] = json!("active");
                changed = true;
            }
        } else {
            terms.push(json!({
                "term": term,
                "restore_revision": revision,
                "sounds_like": srv_sl,
                "source": srv_source,
                "state": srv_state,
                "added": now,
                "hits": srv_hits,
                "seen": srv_seen,
            }));
            changed = true;
        }
    }

    // Drop stale active `team` terms that an admin deleted from the server (keep user tombstones intact).
    let before_len = terms.len();
    terms.retain(|t| {
        if t["source"].as_str() == Some("team") && matches!(t["state"].as_str(), Some("active" | "suggested")) {
            let k = normalize_term_key(t["term"].as_str().unwrap_or(""));
            return server_cloud_keys.contains(&k);
        }
        true
    });
    if terms.len() != before_len {
        changed = true;
    }

    if prune_suggestions(doc) {
        changed = true;
    }

    changed
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn web_restore_reactivates_a_hidden_team_word_once() {
        let mut doc = json!({"terms":[{"term":"lookee","state":"rejected","source":"learned"}]});
        let team = [json!({"scope":"team","source":"manual","term":"Lookee","restore_revision":1})];
        assert!(merge_cloud_sync(&mut doc, &team, &[], "now"));
        assert_eq!(active(&doc)[0]["source"], "team");
        assert_eq!(active(&doc)[0]["term"], "Lookee");
        assert!(remove(&mut doc, "Lookee"));
        assert_eq!(payload_for_sync(&doc)[0]["restore_revision"], 1);
        assert!(!merge_cloud_sync(&mut doc, &team, &[], "now"));
        assert!(active(&doc).is_empty());
    }

    #[test]
    fn add_remove_rename() {
        let mut d = json!({});
        assert_eq!(add(&mut d, "Blurt, 豆包、Typeless", "2026-11-02"), 3);
        assert_eq!(d["schema"], SCHEMA);
        assert_eq!(active(&d).len(), 3);
        // already there: nothing new
        assert_eq!(add(&mut d, "blurt", "x"), 0);
        assert!(remove(&mut d, "豆包"));
        assert_eq!(active(&d).len(), 2);
        assert_eq!(listed(&d).len(), 2);
        // added again: back, not doubled
        assert_eq!(add(&mut d, "豆包", "x"), 1);
        assert_eq!(d["terms"].as_array().unwrap().len(), 3);
        assert!(rename(&mut d, "Typeless", "Typeless AI"));
        assert!(!rename(&mut d, "Typeless AI", "Blurt")); // another term's name
        assert!(rename(&mut d, "blurt", "Blurt")); // its own, re-cased
        assert!(!rename(&mut d, "nope", "x"));
        assert!(!remove(&mut d, "nope"));
    }

    #[test]
    fn suggestions_are_listed_not_used() {
        let mut d = json!({"terms": [{"term": "GIF", "state": "suggested"}, {"term": "Peep"}]});
        assert_eq!(active(&d).len(), 1); // a term without a state is active
        assert_eq!(listed(&d).len(), 2);
        assert!(set_state(&mut d, "gif", "active"));
        assert_eq!(active(&d).len(), 2);
        assert!(set_state(&mut d, "GIF", "rejected"));
        assert_eq!(listed(&d).len(), 1);
    }

    #[test]
    fn cloud_sync_respects_tombstones_priority_and_sounds_like_union() {
        let mut doc = json!({
            "schema": 2,
            "terms": [
                {"term": "Hindsight", "sounds_like": [], "source": "team", "state": "removed", "hits": 0, "seen": 0},
                {"term": "BlurtCore", "sounds_like": ["blurt core"], "source": "manual", "state": "active", "hits": 3, "seen": 1},
                {"term": "OldTeamTerm", "sounds_like": [], "source": "team", "state": "active", "hits": 0, "seen": 1}
            ]
        });
        let server_terms = vec![
            json!({"term": "Hindsight", "term_key": "hindsight", "scope": "team", "source": "team", "state": "active", "sounds_like": ["handinsight"]}),
            json!({"term": "BlurtCore", "term_key": "blurtcore", "scope": "team", "source": "team", "state": "active", "sounds_like": ["blurt-core"], "hits": 5}),
            json!({"term": "pgvector", "term_key": "pgvector", "scope": "user", "source": "auto", "state": "active", "sounds_like": ["pg vector"]}),
        ];
        let changed = merge_cloud_sync(&mut doc, &server_terms, &[], "2026-12-04T10:00:00Z");
        assert!(changed);

        let visible = listed(&doc);
        // Hindsight stays hidden (removed tombstone wins), OldTeamTerm dropped (deleted by admin)
        assert!(!visible.iter().any(|t| t["term"] == "Hindsight"));
        assert!(!visible.iter().any(|t| t["term"] == "OldTeamTerm"));

        // BlurtCore keeps manual source, unions sounds_like, takes max hits
        let bc = visible.iter().find(|t| t["term"] == "BlurtCore").unwrap();
        assert_eq!(bc["source"], "manual");
        assert_eq!(bc["hits"], 5);
        assert_eq!(bc["sounds_like"].as_array().unwrap().len(), 2);

        // pgvector added as auto active
        let pgv = visible.iter().find(|t| t["term"] == "pgvector").unwrap();
        assert_eq!(pgv["source"], "auto");
        assert_eq!(pgv["state"], "active");
    }

    #[test]
    fn suggestions_are_capped_to_latest_twenty() {
        let mut arr = vec![json!({"term": "ActiveWord", "state": "active"})];
        for i in 1..=25 {
            arr.push(json!({
                "term": format!("Sug{i:02}"),
                "state": "suggested",
                "added": format!("2026-12-01T00:{i:02}:00Z")
            }));
        }
        let mut doc = json!({"terms": arr});
        let visible = listed(&doc);
        let sug: Vec<&str> = visible
            .iter()
            .filter(|t| t["state"] == "suggested")
            .filter_map(|t| t["term"].as_str())
            .collect();
        assert_eq!(sug.len(), 20);
        assert_eq!(sug[0], "Sug25");
        assert_eq!(sug[19], "Sug06");
        assert!(prune_suggestions(&mut doc));
        assert_eq!(doc["terms"].as_array().unwrap().len(), 21);
    }
}
