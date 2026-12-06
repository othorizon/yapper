// Follows the app in front and keeps the current project in sync with the per-app rules (BlurtCore
// CurrentProjectRules; docs/design/hindsight-memory.md §4.2). The Windows/Linux app's project_rules.rs does the same.
//
// When another ordinary app comes to the front (not Yapper itself, and not a background agent): its default project,
// else (with "Use Each App's Last Project" on) its last project, else the current project stays. A manual switch from
// the island, menu bar, main window or Settings never changes an app's default, and — with the setting on — is saved
// as the app's last project. A deleted or read-only project resolves to Unassigned with a note on the island.
import AppKit
import BlurtCore

final class ProjectRouting {
    static let shared = ProjectRouting()

    private enum Pending: Equatable { case none, to(String?) }

    /// Bundle id of the last non-Yapper regular app in front.
    private var front: String?
    /// Target of an in-flight rule-driven `projects.py use`, so a capture started meanwhile uses it immediately.
    private var pending: Pending = .none
    private var observer: NSObjectProtocol?

    private init() {}

    /// Starts observing foreground app switches (once; on the main thread). Notes the app in front at launch without
    /// running a rule, so the current project from before the restart stays.
    func start() {
        guard observer == nil else { return }
        let me = ProcessInfo.processInfo.processIdentifier
        if let f = NSWorkspace.shared.frontmostApplication,
           f.activationPolicy == .regular, f.processIdentifier != me,
           let b = f.bundleIdentifier, !b.isEmpty {
            front = b
        }
        observer = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didActivateApplicationNotification,
            object: nil, queue: .main
        ) { [weak self] n in
            guard let a = n.userInfo?[NSWorkspace.applicationUserInfoKey] as? NSRunningApplication,
                  a.activationPolicy == .regular,
                  a.processIdentifier != me else { return }
            self?.frontChanged(a.bundleIdentifier)
        }
    }

    /// Checks the app in front right now (before a notification arrives) so a capture started immediately follows it.
    func syncFront(_ app: NSRunningApplication? = nil) {
        let a = app ?? DictationFrontApp.current
        guard let a = a, a.processIdentifier != ProcessInfo.processInfo.processIdentifier else { return }
        frontChanged(a.bundleIdentifier)
    }

    /// The server project a dictation or voice note started now goes into: the current project, or the one a rule is
    /// switching to (nil = Unassigned).
    var dictationProjectID: String? {
        let store = ProjectStore.shared
        switch pending {
        case .to(let id): return id.flatMap { ProjectStore.serverProjectID(store.project(id: $0)) }
        case .none: return store.dictationProjectID
        }
    }

    /// Where a recording or snap started now goes: the current writable project (or the one a rule is switching to),
    /// else Unassigned.
    var captureTarget: Project {
        let store = ProjectStore.shared
        switch pending {
        case .to(let id): return ProjectStore.captureTarget(current: id.flatMap(store.project(id:)), inbox: store.inbox)
        case .none: return store.captureTarget
        }
    }

    /// `app` (a bundle id) came to the front: applies Default Project by App / last project when another app was in
    /// front before.
    func frontChanged(_ app: String?) {
        guard let app = app, !app.isEmpty, front != app else { return }
        front = app
        let store = ProjectStore.shared
        let rules = CurrentProjectRules.load()
        guard let sw = rules.onFront(app, usable: { CurrentProjectRules.usable(store.project(id: $0)) }) else { return }
        if sw.current != store.currentID {
            setCurrent(sw.current)
        }
        if sw.notice {
            sayUnavailable()
        }
    }

    /// A manual switch (island, menu bar, main window, Settings) to `id` (nil = Unassigned) succeeded: saved as the
    /// front app's last project while the setting is on.
    func picked(_ id: String?) {
        pending = .none
        let rules = CurrentProjectRules.load()
        guard let app = rules.remembers(front: front) else { return }
        let target: String
        if let id = id, !id.isEmpty, !["inbox", "auto", "none"].contains(id) {
            target = id
        } else {
            target = CurrentProjectRules.unassigned
        }
        if rules.last[app] == target { return }
        var next = rules.last
        next[app] = target
        Config.shared.set("record.dictation.app_last_projects", next)
    }

    /// Called after a cloud project sync: when the previous current project was deleted or turned read-only (cleared
    /// by `projects.py sync-cloud`), tell the user on the island.
    func afterSync(before: String?) {
        let store = ProjectStore.shared
        guard let before = before, store.currentID != before,
              CurrentProjectRules.lost(before, usable: { CurrentProjectRules.usable(store.project(id: $0)) }) else { return }
        sayUnavailable()
    }

    private func setCurrent(_ current: String?) {
        let want: Pending = .to(current)
        pending = want
        Task {
            do { try await ProjectStore.shared.use(current) }
            catch { emit(["event": "project_rule_use_failed", "project": current ?? "inbox", "error": "\(error)"]) }
            await MainActor.run {
                if self.pending == want { self.pending = .none }
                island.projectChanged()
            }
        }
    }

    private func sayUnavailable() {
        var t = Island.Toast(text: Loc.t("capture.project.unavailable", table: "Capture"), actionTitle: nil, action: nil)
        t.key = "project-unavailable"
        t.icon = .warning
        island.toast(t)
    }
}
