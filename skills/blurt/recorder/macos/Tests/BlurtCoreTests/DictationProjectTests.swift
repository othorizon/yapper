// A dictation goes into the current project when it is a cloud project this member can write to, else Unassigned
// (docs/design/hindsight-memory.md §4); the history shows each dictation's project as the cloud reports it.
import Foundation
import XCTest
@testable import BlurtCore

final class DictationProjectTests: XCTestCase {
    func p(_ id: String, cloud: Bool, permission: String) -> Project {
        Project(id: id, name: id, key: "K", slug: id, description: "", path: URL(fileURLWithPath: "/tmp/\(id)"),
                store: URL(fileURLWithPath: "/tmp/\(id)/.blurt"), isInbox: false, isGitRepo: false,
                modules: [], lastUsed: nil, pinned: false, isCloud: cloud, permission: permission)
    }

    func testOnlyAWritableCloudProjectNamesTheDictationsProject() {
        XCTAssertEqual(ProjectStore.serverProjectID(p("01W", cloud: true, permission: "write")), "01W")
        XCTAssertEqual(ProjectStore.serverProjectID(p("01O", cloud: true, permission: "owner")), "01O")
        XCTAssertNil(ProjectStore.serverProjectID(p("01R", cloud: true, permission: "read")))   // read-only: Unassigned
        XCTAssertNil(ProjectStore.serverProjectID(p("local", cloud: false, permission: "owner")))
        XCTAssertNil(ProjectStore.serverProjectID(nil))
    }

    func testTheHistoryShowsTheCloudsProjectForEachDictation() throws {
        let json = """
        [{"take_id": "a", "project_id": "01GW", "project_name": "Gateway", "project_memory_status": "filtered_non_work"},
         {"take_id": "c", "timestamp": "2026-11-16T12:00:00Z", "raw_text": "hi", "source_type": "dictation",
          "project_id": "01GW", "project_name": "Gateway", "project_memory_status": "included", "project_summary": "Did X"}]
        """
        let cloud = try JSONDecoder().decode([TeamVoiceAsset].self, from: Data(json.utf8))
        let local = [DictationEntry(id: "a", time: Date(timeIntervalSince1970: 10), app: "Notes", bundle: nil, duration: 2,
                                    raw: "one", polished: nil, text: "one", model: nil, fellBack: false, reason: nil,
                                    insert: "pasted"),
                     DictationEntry(id: "b", time: Date(timeIntervalSince1970: 20), app: "Notes", bundle: nil, duration: 2,
                                    raw: "two", polished: nil, text: "two", model: nil, fellBack: false, reason: nil,
                                    insert: "pasted")]
        let out = DictationHistory.mergeCloudAssets(local: local, cloud: cloud)
        let row = { (id: String) in out.first { $0.id == id } }
        XCTAssertEqual(row("a")?.projectName, "Gateway")
        XCTAssertEqual(row("a")?.projectMemoryStatus, "filtered_non_work")
        XCTAssertEqual(row("c")?.projectName, "Gateway")
        XCTAssertEqual(row("c")?.projectSummary, "Did X")
        // a local take the cloud doesn't know (before the upgrade, or never synced): Unassigned
        XCTAssertNil(row("b")?.projectID)
        XCTAssertNil(row("b")?.projectName)
    }
}
