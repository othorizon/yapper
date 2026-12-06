// The current project follows the app in front (docs/design/hindsight-memory.md §4.2; the Windows/Linux app's
// project_rules.rs). Saved on this Mac only, in config.json record.dictation:
//
//   remember_last_project_per_app   Bool — Use the app's last project
//   app_project_bindings            [bundle id: project id | "unassigned"] — Default project by app
//   default_project                Optional project id or "unassigned", used when neither app rule applies
//   app_last_projects               [bundle id: project id | "unassigned"] — written on every manual switch while on
//
// The current project itself stays ProjectStore's (projects.json, projects.py use), so it survives a restart as before.
// When another app comes to the front: its default project, else (setting on) its last project, else the default project
// if configured. A manual switch only changes the current project — never the app's default — and, with the setting
// on, is saved as the app's last project. A project that was deleted or that this member can no longer write to gives
// Unassigned, and the island says so. tests/current-project-rules/vectors.json holds the cases both apps must agree on
// (CurrentProjectRulesTests).
import Foundation

public struct CurrentProjectRules: Equatable {
    /// The target that means Unassigned in the two tables.
    public static let unassigned = "unassigned"

    public var defaultProject: String?
    public var rememberLast: Bool
    public var bindings: [String: String]
    public var last: [String: String]

    public init(rememberLast: Bool = false, bindings: [String: String] = [:], last: [String: String] = [:], defaultProject: String? = nil) {
        self.defaultProject = defaultProject.flatMap { $0.isEmpty ? nil : $0 }
        self.rememberLast = rememberLast; self.bindings = bindings; self.last = last
    }

    /// From config.json's record.dictation (keys an earlier version kept there — the team switch, the excluded apps —
    /// are ignored).
    public init(dictation d: [String: Any]) {
        func table(_ v: Any?) -> [String: String] {
            (v as? [String: Any] ?? [:]).compactMapValues { ($0 as? String).flatMap { $0.isEmpty ? nil : $0 } }
        }
        self.init(rememberLast: d["remember_last_project_per_app"] as? Bool ?? false,
                  bindings: table(d["app_project_bindings"]), last: table(d["app_last_projects"]),
                  defaultProject: d["default_project"] as? String)
    }

    public static func load(from config: Config = .shared) -> CurrentProjectRules {
        CurrentProjectRules(dictation: (config["record.dictation"] as? [String: Any]) ?? [:])
    }

    /// What the current project becomes: `current` nil = Unassigned; `notice`: the project asked for couldn't be used
    /// (deleted, or read-only now), so Unassigned it is — said on the island.
    public struct Switch: Equatable {
        public let current: String?
        public let notice: Bool
        public init(current: String?, notice: Bool) { self.current = current; self.notice = notice }
    }

    /// `app` came to the front (another app was in front before): what the current project becomes, or nil — it stays.
    public func onFront(_ app: String, usable: (String) -> Bool) -> Switch? {
        guard let target = bindings[app] ?? (rememberLast ? last[app] : nil) ?? defaultProject else { return nil }
        return Self.resolve(target, usable: usable)
    }

    /// A manual switch while `front` is in front: the app whose last project it becomes (setting on).
    public func remembers(front: String?) -> String? {
        guard rememberLast, let f = front, !f.isEmpty else { return nil }
        return f
    }

    /// A project id or "unassigned" → the current project it gives.
    public static func resolve(_ target: String, usable: (String) -> Bool) -> Switch {
        if target.isEmpty || [unassigned, "inbox", "auto"].contains(target) { return Switch(current: nil, notice: false) }
        return usable(target) ? Switch(current: target, notice: false) : Switch(current: nil, notice: true)
    }

    /// The current project can't take anything any more (deleted, read-only now): Unassigned, said on the island.
    public static func lost(_ current: String?, usable: (String) -> Bool) -> Bool {
        guard let c = current else { return false }
        return !usable(c)
    }

    /// A project of this Mac's list this member can file into (a missing folder still counts: Locate… handles it).
    public static func usable(_ project: Project?) -> Bool { project.map { !$0.isInbox && $0.canEdit } ?? false }
}
