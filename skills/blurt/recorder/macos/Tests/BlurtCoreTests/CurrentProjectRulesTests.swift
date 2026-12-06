// CurrentProjectRules: the current project follows the app in front. tests/current-project-rules/vectors.json pins
// what both apps do (the Windows/Linux app's project_rules.rs tests read it too), so the two can't drift.
import Foundation
import XCTest
@testable import BlurtCore

final class CurrentProjectRulesTests: XCTestCase {
    var repo: URL { URL(fileURLWithPath: #filePath).deletingLastPathComponent().appendingPathComponent("../../../../../..").standardizedFileURL }

    /// One case, played on the same functions the app uses (ProjectRouting).
    struct Sim {
        var rules: CurrentProjectRules
        var current: String?
        var front: String?
        var projects: [String: String]

        func usable(_ id: String) -> Bool { projects[id].map { $0 != "read" } ?? false }

        /// → whether the island says the project couldn't be used
        mutating func step(_ s: [String: Any]) -> Bool {
            if let app = s["front"] as? String {
                if front == app { return false }
                front = app
                guard let sw = rules.onFront(app, usable: usable) else { return false }
                current = sw.current
                return sw.notice
            }
            if let app = s["launch"] as? String { front = app; return false }
            if let t = s["pick"] as? String {
                let sw = CurrentProjectRules.resolve(t, usable: usable)
                current = sw.current
                if !sw.notice, let app = rules.remembers(front: front) { rules.last[app] = t }
                return sw.notice
            }
            var gone = false
            if let id = s["delete"] as? String { projects[id] = nil; gone = true }
            if let id = s["read_only"] as? String { projects[id] = "read"; gone = true }
            if gone {
                if CurrentProjectRules.lost(current, usable: usable) { current = nil; return true }
                return false
            }
            if let on = s["remember_last"] as? Bool { rules.rememberLast = on; return false }
            if let b = s["bind"] as? [String: Any] {
                for (app, p) in b { rules.bindings[app] = p as? String }
                return false
            }
            XCTFail("unknown step \(s)")
            return false
        }
    }

    func testTheSharedVectorsHold() throws {
        let d = try Data(contentsOf: repo.appendingPathComponent("tests/current-project-rules/vectors.json"))
        let cases = (try JSONSerialization.jsonObject(with: d) as? [String: Any])?["cases"] as? [[String: Any]] ?? []
        XCTAssertGreaterThanOrEqual(cases.count, 10)
        for c in cases {
            let name = c["name"] as? String ?? ""
            let st = c["start"] as? [String: Any] ?? [:]
            var sim = Sim(rules: CurrentProjectRules(dictation: ["remember_last_project_per_app": st["remember_last"] as Any,
                                                                 "default_project": st["default_project"] as Any,
                                                                 "app_project_bindings": st["bindings"] as Any,
                                                                 "app_last_projects": st["last"] as Any]),
                          current: st["current"] as? String, front: nil,
                          projects: st["projects"] as? [String: String] ?? [:])
            for (i, s) in (c["steps"] as? [[String: Any]] ?? []).enumerated() {
                let notice = sim.step(s)
                XCTAssertEqual(sim.current, s["current"] as? String, "\(name): step \(i)")
                XCTAssertEqual(notice, s["notice"] as? Bool ?? false, "\(name): step \(i) notice")
                if let last = s["last"] as? [String: String] {
                    XCTAssertEqual(sim.rules.last, last, "\(name): step \(i) last")
                }
            }
        }
    }

    func testOldKeysInTheConfigAreIgnored() {
        let r = CurrentProjectRules(dictation: ["share_dictation_to_team": false,
                                                "excluded_apps": [["platform": "macos", "id": "com.tencent.xinWeChat"]],
                                                "app_project_bindings": ["com.tencent.xinWeChat": "unassigned", "bad": 3]])
        XCTAssertFalse(r.rememberLast)
        XCTAssertEqual(r.bindings, ["com.tencent.xinWeChat": "unassigned"])
        XCTAssertEqual(r.last, [:])
        XCTAssertEqual(CurrentProjectRules(dictation: [:]), CurrentProjectRules())
    }

    func testAReadOnlyOrMissingProjectIsNotUsable() {
        let writable = Project(id: "w", name: "W", key: "W", slug: "w", description: "",
                               path: URL(fileURLWithPath: "/tmp/w"), store: URL(fileURLWithPath: "/tmp/w/.blurt"),
                               isInbox: false, isGitRepo: false, modules: [], lastUsed: nil, pinned: false,
                               isCloud: true, permission: "write")
        let readOnly = Project(id: "r", name: "R", key: "R", slug: "r", description: "",
                               path: URL(fileURLWithPath: "/tmp/r"), store: URL(fileURLWithPath: "/tmp/r/.blurt"),
                               isInbox: false, isGitRepo: false, modules: [], lastUsed: nil, pinned: false,
                               isCloud: true, permission: "read")
        XCTAssertTrue(CurrentProjectRules.usable(writable))
        XCTAssertFalse(CurrentProjectRules.usable(readOnly))
        XCTAssertFalse(CurrentProjectRules.usable(nil))
    }
}
