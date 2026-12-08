// Cloud projects use managed local cache directories recreated on demand, so filing never blocks on folder_missing.
import XCTest
@testable import BlurtCore

final class MissingFolderTests: XCTestCase {
    func testCloudCacheProjectsAlwaysAllowFiling() {
        XCTAssertEqual(ProjectStore.filing(project: "p-1", exists: false), .file)
        XCTAssertEqual(ProjectStore.filing(project: "p-1", exists: true), .file)
        XCTAssertEqual(ProjectStore.filing(project: "inbox", exists: false), .file)
        XCTAssertEqual(ProjectStore.filing(project: "p-unknown", exists: nil), .file)
    }
}
