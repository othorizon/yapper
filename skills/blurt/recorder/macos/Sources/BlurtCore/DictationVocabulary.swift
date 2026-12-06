// Dictation's custom words (docs/design/dictation.md §Custom words). Signed-in sessions edit the server vocabulary.
// The local harness owns $BLURT_HOME/dictation/vocabulary.json (the Dictation page's Words tab adds and removes, the learner suggests, the seed adds the obvious
// ones); scripts/dictation_vocab.py reads it. The words are hints to the models — the speech model's context / prompt /
// hotwords and polish's word list — never rules: nothing replaces one string with another.
//
//   {"schema": 2, "terms": [{"term", "sounds_like": [...], "source": manual|learned|project|default,
//                            "state": active|suggested|rejected|removed, "added", "hits", "seen"}]}
//
//   sounds_like what a speech model wrote instead (learned from the user's fixes): it only says when a word is
//               relevant (dictation_vocab.ranked / relevant), so it is one the models are told about
//   active      used (the models get it)
//   suggested   learned once from a fix (the after-typing watch, or a saved correction); accepted by the user, or by
//               itself the second time the same fix is seen. A term never has sentence punctuation in it.
//   rejected    a learned word the user turned down: never suggested again
//   removed     a seeded word the user removed: never seeded again
//
// Schema 2 (`migrate`, run once by `seed`): the seed is a short list of product names; a word of the older, longer seed
// the user never touched goes (people's names among them; one they used or corrected stays as theirs), and the
// sounds-likes the old seed shipped are dropped.
import Foundation

public struct VocabTerm: Equatable, Identifiable, Hashable {
    /// manual (the user's own), learned (from a fix), auto (mined from the user's own dictations), team (shared team
    /// vocabulary), project (the projects' names and keys), default (built in: the product names nearly every user says,
    /// `DictationVocabulary.builtIn`) — removable
    public enum Source: String { case manual, learned, auto, team, project, builtIn = "default" }
    public enum State: String { case active, suggested, rejected, removed }

    public var term: String
    public var soundsLike: [String]
    public var source: Source
    public var state: State
    public var added: Date
    public var hits: Int
    /// learned: how many times the user made this fix
    public var restoreRevision = 0
    public var seen: Int
    public var id: String { term }

    public init(term: String, soundsLike: [String] = [], source: Source = .manual, state: State = .active,
                added: Date = Date(), hits: Int = 0, seen: Int = 0) {
        self.term = term; self.soundsLike = soundsLike; self.source = source; self.state = state
        self.added = added; self.hits = hits; self.seen = seen
    }

    public var json: [String: Any] {
        ["term": term, "sounds_like": soundsLike, "source": source.rawValue, "state": state.rawValue,
         "restore_revision": restoreRevision, "added": DictationEntry.iso.string(from: added), "hits": hits, "seen": seen]
    }

    init?(json o: [String: Any]) {
        guard let t = (o["term"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty else { return nil }
        term = t
        soundsLike = (o["sounds_like"] as? [String]) ?? []
        source = Source(rawValue: o["source"] as? String ?? "") ?? .manual
        state = State(rawValue: o["state"] as? String ?? "") ?? .active
        added = (o["added"] as? String).flatMap { DictationEntry.iso.date(from: $0) } ?? Date(timeIntervalSince1970: 0)
        hits = o["hits"] as? Int ?? 0
        restoreRevision = o["restore_revision"] as? Int ?? 0
        seen = o["seen"] as? Int ?? 0
    }
}

public final class DictationVocabulary {
    public static let shared = DictationVocabulary()
    public static var defaultURL: URL { BlurtPaths.home.appendingPathComponent("dictation/vocabulary.json") }

    private let fixedURL: URL?
    private let lock = NSLock()
    public init(url: URL? = nil) { fixedURL = url }
    public var url: URL { fixedURL ?? DictationVocabulary.defaultURL }

    /// The built-in words (source `default`): the agents, editors, AI labs and models this app's users dictate about
    /// all day, and the app's own name. Short on purpose — no people, no sounds-likes: the speech model is told the
    /// names (docs/design/dictation.md §Custom words). Removable: a removed one is never seeded again.
    public static let builtIn: [String] = [
        "Claude Code", "Claude", "Codex", "Cursor", "Typeless", "MCP", "GitHub", "worktree", "tmux",
        "OpenAI", "Anthropic", "ChatGPT", "DeepSeek", "Qwen", "Gemini", "Kimi", "Ollama", "blurt", "口喷鸡",
    ]

    /// The file format this code writes; an older file is migrated once by `seed`.
    public static let schema = 2

    /// What the schema-1 seed added that `builtIn` no longer has, and the sounds-likes it shipped. Migration data
    /// only: an untouched retired word goes, a shipped sounds-like is dropped.
    static let retiredSeed: Set<String> = [
        "GPT", "Grok", "xAI", "Llama", "Gemma", "Mistral", "Hugging Face", "Perplexity", "Copilot", "Windsurf",
        "Midjourney", "Sora", "MiniMax", "Nvidia", "Wispr Flow", "OpenClaw", "PR", "Sam Altman", "Dario", "Musk",
    ]
    static let retiredSoundsLikes: [String: [String]] = [
        "Claude Code": ["cloud code", "clock code", "claude co"], "Codex": ["codec", "codecs", "kodex"],
        "blurt": ["blurred", "blurr"], "口喷鸡": ["口喷机", "口碰鸡"], "ChatGPT": ["chat gpt"],
        "Typeless": ["type less", "TypePlus"], "OpenClaw": ["open claw"], "tmux": ["t mux"], "GitHub": ["git hub"],
        "worktree": ["work tree"],
    ]

    // A signed-in session keeps only the server view and unacknowledged edits in memory.
    private var cloudAccount: String?
    private var confirmed: [VocabTerm] = []
    private var snapshot: [VocabTerm] = []
    private var pending: [String: VocabTerm] = [:]
    private var onCloudEdit: (() -> Void)?

    public func useCloud(account: String?, onEdit: @escaping () -> Void) {
        lock.lock(); defer { lock.unlock() }
        if account != cloudAccount { confirmed = []; snapshot = []; pending = [:] }
        cloudAccount = account
        onCloudEdit = onEdit
    }

    public func pendingEdits() -> [String: VocabTerm] {
        lock.lock(); defer { lock.unlock() }
        return pending
    }

    public func editPayload(_ edits: [String: VocabTerm]) -> [[String: Any]] {
        lock.lock(); defer { lock.unlock() }
        let revisions = Dictionary(confirmed.map { (Self.normalizeTermKey($0.term), $0.restoreRevision) }, uniquingKeysWith: max)
        return edits.map { key, edit in
            var payload = edit.json
            payload["if_revision"] = revisions[key] ?? 0
            return payload
        }
    }

    public func legacyPayload() throws -> [[String: Any]] {
        lock.lock(); defer { lock.unlock() }
        guard FileManager.default.fileExists(atPath: url.path) else { return [] }
        let data = try Data(contentsOf: url)
        guard let doc = try JSONSerialization.jsonObject(with: data) as? [String: Any],
              let terms = doc["terms"] as? [[String: Any]] else { throw CocoaError(.fileReadCorruptFile) }
        var legacy = terms.compactMap(VocabTerm.init(json:))
        if (doc["schema"] as? Int ?? 1) < Self.schema { Self.migrate(&legacy) }
        return legacy.map(\.json)
    }

    public func receiveCloud(_ terms: [TeamVocabTerm], acknowledged: [String: VocabTerm], account: String) {
        lock.lock(); defer { lock.unlock() }
        guard cloudAccount == account else { return }
        confirmed = terms.map { t in
            var word = VocabTerm(term: t.term, soundsLike: t.soundsLike,
                                 source: VocabTerm.Source(rawValue: t.source) ?? .manual,
                                 state: VocabTerm.State(rawValue: t.state) ?? .active,
                                 added: Date(timeIntervalSince1970: 0), hits: t.hits, seen: t.seen)
            word.restoreRevision = t.restoreRevision
            return word
        }
        finishEdits(acknowledged)
    }

    public func rejectCloudEdits(_ edits: [String: VocabTerm], account: String) {
        lock.lock(); defer { lock.unlock() }
        if cloudAccount == account { finishEdits(edits) }
    }

    private func finishEdits(_ edits: [String: VocabTerm]) {
        for (key, edit) in edits where pending[key] == edit { pending.removeValue(forKey: key) }
        snapshot = confirmed.filter { pending[Self.normalizeTermKey($0.term)] == nil }
        snapshot.append(contentsOf: pending.values)
    }

    // MARK: reading

    public func load() -> [VocabTerm] {
        lock.lock(); defer { lock.unlock() }
        return read()
    }

    private func read() -> [VocabTerm] { readFile().terms }

    /// The file's schema (nil: no file yet) and its terms.
    private func readFile() -> (schema: Int?, terms: [VocabTerm]) {
        if cloudAccount != nil { return (Self.schema, snapshot) }
        guard let d = try? Data(contentsOf: url), let o = try? JSONSerialization.jsonObject(with: d) as? [String: Any] else { return (nil, []) }
        return (o["schema"] as? Int ?? 1, (o["terms"] as? [[String: Any]] ?? []).compactMap(VocabTerm.init(json:)))
    }

    private func write(_ terms: [VocabTerm], schema: Int) {
        if cloudAccount != nil {
            var before: [String: VocabTerm] = [:]
            for t in snapshot { before[Self.normalizeTermKey(t.term)] = t }
            for t in terms {
                let key = Self.normalizeTermKey(t.term)
                if before.removeValue(forKey: key) != t { pending[key] = t }
            }
            for (key, previous) in before { var t = previous; t.state = .removed; pending[key] = t }
            snapshot = terms
            onCloudEdit?()
            return
        }
        let o: [String: Any] = ["schema": schema, "terms": terms.map(\.json)]
        guard let d = try? JSONSerialization.data(withJSONObject: o, options: [.prettyPrinted, .sortedKeys]) else { return }
        try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try? d.write(to: url, options: .atomic)
    }

    /// Read, change, write — under the lock. Returns what `change` returned. A new file is written in this schema; an
    /// older one keeps its own until `seed` migrates it.
    @discardableResult
    private func edit<T>(_ change: (inout [VocabTerm]) -> T) -> T {
        lock.lock(); defer { lock.unlock() }
        let file = readFile()
        var all = file.terms
        let r = change(&all)
        if all != file.terms { write(all, schema: file.schema ?? DictationVocabulary.schema) }
        return r
    }

    /// The file's terms as JSON objects, changed under the lock (the Dictation Lab's Undo of what a correction taught:
    /// every key of a term is kept, also ones this app doesn't know).
    public func editRaw(_ change: (inout [[String: Any]]) -> Void) {
        lock.lock(); defer { lock.unlock() }
        if cloudAccount != nil {
            var terms = snapshot.map(\.json)
            change(&terms)
            write(terms.compactMap(VocabTerm.init(json:)), schema: Self.schema)
            return
        }
        let o = (try? Data(contentsOf: url)).flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } ?? [:]
        var terms = o["terms"] as? [[String: Any]] ?? []
        change(&terms)
        var out = o
        out["schema"] = o["schema"] ?? DictationVocabulary.schema
        out["terms"] = terms
        guard let d = try? JSONSerialization.data(withJSONObject: out, options: [.prettyPrinted, .sortedKeys]) else { return }
        try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try? d.write(to: url, options: .atomic)
    }

    /// The words in use (what ASR and polish get), most used first.
    public func active() -> [VocabTerm] { load().filter { $0.state == .active }.sorted { $0.hits > $1.hits } }
    /// Learned once, waiting for the user (or a second sighting).
    public func suggestions() -> [VocabTerm] { load().filter { $0.state == .suggested } }
    /// The active words the user sees as theirs (added, learned, their projects'), in the file's order.
    public func userWords() -> [VocabTerm] { load().filter { $0.state == .active && $0.source != .builtIn } }
    /// The Words tab's groups of the active words: the user's own (added, learned from their corrections, auto-mined)
    /// and their projects' names and keys (seeded — shown apart, so nobody wonders whether they added them).
    public static func groups(_ all: [VocabTerm]) -> (own: [VocabTerm], projects: [VocabTerm], builtIn: [VocabTerm]) {
        let active = all.filter { $0.state == .active }
        return (active.filter { $0.source == .manual || $0.source == .learned || $0.source == .auto },
                active.filter { $0.source == .project },
                active.filter { $0.source == .builtIn })
    }
    /// The active team-shared words (shown in their own Team section in the Words tab).
    public static func team(_ all: [VocabTerm]) -> [VocabTerm] {
        all.filter { $0.state == .active && $0.source == .team }
    }
    /// The active built-in words (the Words tab shows them on one folded line).
    public func builtInWords() -> [VocabTerm] { load().filter { $0.state == .active && $0.source == .builtIn } }

    /// What a request to the speech / polish server carries: [{"term","sounds_like","source","hits"}] — what the file
    /// says, so the server ranks them exactly as it does the file's own words (the Dictation Lab, the CLI's --vocab):
    /// dictation_vocab.ranked picks by relevance, source and use, and orders by name, never by the hit counts.
    public func payload() -> [[String: Any]] {
        active().map { ["term": $0.term, "sounds_like": $0.soundsLike, "source": $0.source.rawValue, "hits": $0.hits] }
    }

    static func key(_ s: String) -> String {
        s.lowercased().components(separatedBy: CharacterSet.whitespaces.union(CharacterSet(charactersIn: "-_.·"))).joined()
    }

    private static func index(_ all: [VocabTerm], _ term: String) -> Int? {
        all.firstIndex { $0.term == term } ?? all.firstIndex { key($0.term) == key(term) && $0.term.lowercased() == term.lowercased() }
    }

    // MARK: the user's edits (the Words tab)

    /// Adds (or brings back) a word. false = empty, or already there and active.
    @discardableResult
    public func add(_ term: String, soundsLike: [String] = [], source: VocabTerm.Source = .manual) -> Bool {
        let t = term.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !t.isEmpty else { return false }
        return edit { all in
            let index = cloudAccount == nil ? Self.index(all, t) : all.firstIndex { Self.normalizeTermKey($0.term) == Self.normalizeTermKey(t) }
            if let i = index {
                if all[i].state == .active && soundsLike.allSatisfy(all[i].soundsLike.contains) { return false }
                all[i].term = t
                all[i].state = .active
                if source == .manual { all[i].source = .manual }
                for s in soundsLike where !all[i].soundsLike.contains(s) && s != t { all[i].soundsLike.append(s) }
                return true
            }
            all.append(VocabTerm(term: t, soundsLike: soundsLike.filter { $0 != t }, source: source))
            return true
        }
    }

    /// Removes a word: a manual one goes; a seeded, auto-mined, or team one is remembered as removed (never pushed back);
    /// a learned one as rejected (never suggested again).
    public func remove(_ term: String) {
        edit { all in
            guard let i = DictationVocabulary.index(all, term) else { return }
            switch all[i].source {
            case .manual: all.remove(at: i)
            case .project, .builtIn, .auto, .team: all[i].state = .removed
            case .learned: all[i].state = .rejected
            }
        }
    }

    /// Normalizes a term identically to the Go server (`vocab.NormalizeTermKey`) for conflict-free sync.
    public static func normalizeTermKey(_ s: String) -> String {
        s.lowercased().components(separatedBy: CharacterSet.whitespacesAndNewlines.union(CharacterSet(charactersIn: "-_"))).joined()
    }

    /// Payload uploaded to `POST /api/v1/vocab/sync`.
    public func payloadForCloudSync() -> [[String: Any]] {
        load().map {
            ["term": $0.term, "sounds_like": $0.soundsLike, "source": $0.source.rawValue,
             "state": $0.state.rawValue, "hits": $0.hits, "seen": $0.seen, "restore_revision": $0.restoreRevision]
        }
    }

    /// Merges server terms and per-user overrides into local `vocabulary.json` without conflicts:
    /// 1. Except after an explicit web restore, a tombstone wins (`removed`/`rejected` locally or in server overrides).
    /// 2. `manual` / `learned` terms are never downgraded to `auto` / `team`.
    /// 3. `sounds_like` merges as a union; `hits` / `seen` take max.
    /// 4. Server `auto` and `team` terms not tombstoned locally are added cleanly.
    @discardableResult
    public func mergeCloudSync(serverTerms: [TeamVocabTerm], serverOverrides: [TeamVocabOverride], now: Date = Date()) -> Bool {
        edit { all in
            let original = all
            var byKey: [String: Int] = [:]
            for (idx, item) in all.enumerated() {
                byKey[Self.normalizeTermKey(item.term)] = idx
            }
            var serverTombstones: [String: VocabTerm.State] = [:]
            for ov in serverOverrides {
                let k = ov.termKey.isEmpty ? Self.normalizeTermKey(ov.term) : ov.termKey
                guard !k.isEmpty else { continue }
                if ov.state == "removed" || ov.state == "rejected" {
                    let st: VocabTerm.State = ov.state == "rejected" ? .rejected : .removed
                    serverTombstones[k] = st
                    if let idx = byKey[k] {
                        all[idx].state = st
                    } else if !ov.term.isEmpty {
                        byKey[k] = all.count
                        all.append(VocabTerm(term: ov.term, soundsLike: ov.extraSoundsLike, source: .auto, state: st, added: now, hits: ov.hits, seen: 0))
                    }
                }
            }
            for st in serverTerms {
                let t = st.term.trimmingCharacters(in: .whitespacesAndNewlines)
                guard !t.isEmpty else { continue }
                let k = st.termKey.isEmpty ? Self.normalizeTermKey(t) : st.termKey
                guard !k.isEmpty else { continue }
                if serverTombstones[k] != nil { continue }
                let src: VocabTerm.Source = {
                    if st.scope == "team" || st.source == "team" { return .team }
                    return VocabTerm.Source(rawValue: st.source) ?? .auto
                }()
                let state: VocabTerm.State = st.state == "suggested" ? .suggested : .active
                if let idx = byKey[k] {
                    if st.restoreRevision > all[idx].restoreRevision {
                        all[idx].restoreRevision = st.restoreRevision
                        let personal = all[idx].source == .manual || all[idx].source == .learned
                        if all[idx].state != .active || !personal {
                            all[idx].term = t
                            all[idx].source = src
                            all[idx].state = state
                        }
                    }
                    if all[idx].state == .removed || all[idx].state == .rejected {
                        continue
                    }
                    // Merge sounds_like union and max hits/seen; never downgrade manual/learned
                    for s in st.soundsLike where !s.isEmpty && s != all[idx].term && !all[idx].soundsLike.contains(s) {
                        all[idx].soundsLike.append(s)
                    }
                    all[idx].hits = max(all[idx].hits, st.hits)
                    all[idx].seen = max(all[idx].seen, st.seen)
                    if all[idx].state == .suggested && state == .active {
                        all[idx].state = .active
                    }
                } else {
                    byKey[k] = all.count
                    all.append(VocabTerm(term: t, soundsLike: st.soundsLike.filter { $0 != t }, source: src, state: state, added: now, hits: st.hits, seen: st.seen))
                    all[all.count - 1].restoreRevision = st.restoreRevision
                }
            }
            return all != original
        }
    }

    public func accept(_ term: String) {
        edit { all in if let i = DictationVocabulary.index(all, term) { all[i].state = .active } }
    }

    public func reject(_ term: String) {
        edit { all in if let i = DictationVocabulary.index(all, term) { all[i].state = .rejected } }
    }

    /// The words the Words tab's add field holds: one per comma, 、, semicolon or line ("Claude, Codex、tmux" → three),
    /// trimmed, each once. (The user's own list punctuation — this reads input, not speech.)
    public static func entries(_ s: String) -> [String] {
        var out: [String] = []
        for p in s.components(separatedBy: CharacterSet(charactersIn: ",，、;；\n")) {
            let t = p.trimmingCharacters(in: .whitespacesAndNewlines)
            if !t.isEmpty, !out.contains(t) { out.append(t) }
        }
        return out
    }

    /// The word is already in use (the add field says so instead of adding it twice).
    public func isActive(_ term: String) -> Bool {
        let all = load()
        return DictationVocabulary.index(all, term.trimmingCharacters(in: .whitespacesAndNewlines)).map { all[$0].state == .active } ?? false
    }

    /// Puts a word back exactly as it was (the Words tab's Undo of a remove, an accept, an ignore, a rename).
    public func restore(_ t: VocabTerm) {
        edit { all in
            if let i = all.firstIndex(where: { $0.term == t.term }) { all[i] = t } else { all.append(t) }
        }
    }

    /// A word spelled differently (the Words tab's double-click): its history stays, under the new spelling. false: empty,
    /// unknown, or the new spelling is already another word.
    @discardableResult
    public func rename(_ term: String, to new: String) -> Bool {
        let n = new.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !n.isEmpty, n != term, !DictationVocabulary.hasSentencePunctuation(n) else { return false }
        return edit { all in
            guard let i = all.firstIndex(where: { $0.term == term }) else { return false }
            if all.indices.contains(where: { j in
                j != i && (all[j].term == n || (cloudAccount != nil && Self.normalizeTermKey(all[j].term) == Self.normalizeTermKey(n)))
            }) { return false }
            all[i].term = n
            if cloudAccount != nil { all[i].source = .manual }
            all[i].soundsLike.removeAll { $0 == n }
            return true
        }
    }

    /// The island's "Undo" right after a word was learned: as if it never happened (a later fix may learn it again).
    public func forget(_ term: String) {
        edit { all in if let i = DictationVocabulary.index(all, term), all[i].source == .learned { all.remove(at: i) } }
    }

    /// A dictation used these words (history and ranking).
    public func recordHits(_ terms: [String]) {
        guard !terms.isEmpty else { return }
        edit { all in for t in terms { if let i = DictationVocabulary.index(all, t) { all[i].hits += 1 } } }
    }

    // MARK: the seed

    /// Adds the obvious words once: each project's name and key (source `project`; at most three words), then the
    /// built-in ones (source `default`). A word the user removed stays removed; nothing already there is touched. An
    /// older file is migrated first. Returns the words added.
    @discardableResult
    public func seed(projects: [(name: String, key: String)]) -> [String] {
        var want: [(term: String, source: VocabTerm.Source)] = []
        for p in projects {
            for t in [p.name, p.key] where DictationVocabulary.seedable(project: t) { want.append((t, .project)) }
        }
        want += DictationVocabulary.builtIn.map { (term: $0, source: VocabTerm.Source.builtIn) }
        lock.lock(); defer { lock.unlock() }
        if cloudAccount != nil { return [] }
        let file = readFile()
        var all = file.terms
        if let s = file.schema, s < DictationVocabulary.schema { DictationVocabulary.migrate(&all) }
        var added: [String] = []
        for (t, source) in want where DictationVocabulary.index(all, t) == nil && !added.contains(t) {
            all.append(VocabTerm(term: t, source: source))
            added.append(t)
        }
        if all != file.terms || file.schema != DictationVocabulary.schema { write(all, schema: DictationVocabulary.schema) }
        return added
    }

    /// A project's name or key worth seeding: 2–40 characters, at most three words, and at most 12 CJK characters
    /// (Chinese doesn't space its words, so a long name is a sentence, not a term).
    static func seedable(project t: String) -> Bool {
        let words = t.split(whereSeparator: { $0 == " " || $0 == "-" || $0 == "_" })
        let cjk = t.unicodeScalars.filter { (0x3400...0x9FFF).contains($0.value) || (0xF900...0xFAFF).contains($0.value) }.count
        return t.count >= 2 && t.count <= 40 && !words.isEmpty && words.count <= 3 && cjk <= 12
    }

    /// Schema 1 → 2: the old built-in words (source `project` then) become `default`; the sounds-likes the old seed
    /// shipped go (the ones learned from the user's fixes stay). A retired seed (still source `default`) and a project
    /// name too long to seed now go when the user never touched them; one the user did touch — used it, or taught it
    /// a sounds-like by a correction — stays as their own word (`learned`, with its hints and hits).
    static func migrate(_ all: inout [VocabTerm]) {
        for i in all.indices {
            if all[i].source == .project && builtIn.contains(all[i].term) { all[i].source = .builtIn }
            if let old = retiredSoundsLikes[all[i].term] { all[i].soundsLike.removeAll { old.contains($0) } }
        }
        all = all.compactMap { t in
            let retired = (t.source == .builtIn && retiredSeed.contains(t.term)) || (t.source == .project && !seedable(project: t.term))
            guard retired else { return t }
            guard t.state == .active, t.hits > 0 || !t.soundsLike.isEmpty else { return nil }
            var kept = t
            kept.source = .learned
            return kept
        }
    }

    // MARK: learning (DictationLearn decides what a fix is)

    public enum Learned: Equatable {
        /// a new word, in use now: the island says "Learned …" once
        case learned(String)
        /// a new suggestion (the Words tab shows it), or one seen again but not yet accepted
        case suggested(String)
        /// already a word: its sounds-like list grew or it was used
        case known(String)
    }

    /// The user saved a corrected version of a dictation (the Dictation page's "Save correction"): every recognition
    /// fix in it (DictationLearn.fixes — small spans that sound or look alike, never a rewrite, never two fixes run
    /// together) is offered. A new word is a suggestion that the page's note adds with one click (and takes back); a
    /// word already on the list gains what was heard. This is how a name gets learned where the after-typing watch
    /// can't see the field (WeChat). It learns words, never replacements. `activate`: in use at once. The same rules
    /// as `dictation_vocab.py learn`.
    @discardableResult
    public func learnCorrection(typed: String, corrected: String, activate: Bool = false,
                                isCommonWord: (String) -> Bool = DictationLearn.isCommonWord) -> [(fix: DictationLearn.Fix, result: Learned?)] {
        DictationLearn.fixes(typed: typed, edited: corrected, isCommonWord: isCommonWord).map {
            ($0, learn(heard: $0.heard, fixed: $0.fixed, explicit: activate))
        }
    }

    /// Sentence or clause punctuation (，。、；：！？ and their ASCII kin): a term never has it — it would be two words
    /// run together ("会话，BA-3"). Hyphens, apostrophes and dots inside a name (BA-3, don't, Node.js) are fine.
    public static func hasSentencePunctuation(_ s: String) -> Bool {
        s.contains { "，。、；：！？,;:!?…".contains($0) }
    }

    /// The user changed `heard` into `fixed` in a dictation. A known word gets `heard` as a sounds-like (a hint that the
    /// word is relevant when it is heard; nothing rewrites it); a new one is a suggestion, used at once when the fix is
    /// only case or spacing ("claude" → "Claude") or the second time the same fix is seen. `explicit`: the user saved
    /// this correction themselves (the Dictation page, the lab) — a new word is used at once. nil = nothing to learn
    /// (a word the user rejected or removed). scripts/dictation_vocab.py `learn` is the same rules for tools outside
    /// the app.
    public func learn(heard: String, fixed: String, explicit: Bool = false) -> Learned? {
        let h = heard.trimmingCharacters(in: .whitespacesAndNewlines), f = fixed.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !h.isEmpty, !f.isEmpty, h != f, !DictationVocabulary.hasSentencePunctuation(f) else { return nil }
        let spelling = DictationVocabulary.key(h) == DictationVocabulary.key(f)
        return edit { all -> Learned? in
            if let i = all.firstIndex(where: { $0.term == f || (cloudAccount != nil && Self.normalizeTermKey($0.term) == Self.normalizeTermKey(f)) }) {
                if cloudAccount != nil, all[i].term != f, all[i].state != .removed, all[i].state != .rejected {
                    all[i].term = f
                    if all[i].source != .manual { all[i].source = .learned }
                }
                switch all[i].state {
                case .rejected, .removed: return nil
                case .active:
                    if !spelling && !all[i].soundsLike.contains(h) { all[i].soundsLike.append(h) }
                    all[i].hits += 1
                    return .known(f)
                case .suggested:
                    all[i].seen += 1
                    if !spelling && !all[i].soundsLike.contains(h) { all[i].soundsLike.append(h) }
                    if all[i].seen >= 2 || explicit { all[i].state = .active; return .learned(f) }
                    return .suggested(f)
                }
            }
            let active = spelling || explicit
            all.append(VocabTerm(term: f, soundsLike: spelling ? [] : [h], source: .learned,
                                 state: active ? .active : .suggested, seen: 1))
            return active ? .learned(f) : .suggested(f)
        }
    }
}
