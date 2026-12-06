import XCTest
@testable import BlurtCore

final class UpdateFeedTests: XCTestCase {
    func testChannelDefaultsToStable() {
        XCTAssertEqual(UpdateFeed.channel(nil), "stable")
        XCTAssertEqual(UpdateFeed.channel(""), "stable")
        XCTAssertEqual(UpdateFeed.channel("beta"), "stable")
        XCTAssertEqual(UpdateFeed.channel(42), "stable")
        XCTAssertEqual(UpdateFeed.channel("stable"), "stable")
        XCTAssertEqual(UpdateFeed.channel("dev"), "dev")
        XCTAssertEqual(UpdateFeed.channel(" Dev\n"), "dev")
    }

    func testAppcastURL() {
        XCTAssertEqual(UpdateFeed.appcastURL(server: "https://team.example.com", channel: "stable", arch: "arm64"),
                       "https://team.example.com/api/v1/releases/appcast.xml?channel=stable&arch=arm64")
        XCTAssertEqual(UpdateFeed.appcastURL(server: "https://team.example.com/ ", channel: "dev", arch: "x86_64"),
                       "https://team.example.com/api/v1/releases/appcast.xml?channel=dev&arch=x86_64")
        XCTAssertEqual(UpdateFeed.appcastURL(server: "http://127.0.0.1:8765/yapper", channel: "nightly", arch: "arm64"),
                       "http://127.0.0.1:8765/yapper/api/v1/releases/appcast.xml?channel=stable&arch=arm64")
    }

    func testNoFeedWithoutAServer() {
        XCTAssertNil(UpdateFeed.appcastURL(server: "", channel: "stable", arch: "arm64"))
        XCTAssertNil(UpdateFeed.appcastURL(server: "  / ", channel: "stable", arch: "arm64"))
        XCTAssertNil(UpdateFeed.appcastURL(server: "team.example.com", channel: "stable", arch: "arm64"))
        XCTAssertNil(UpdateFeed.appcastURL(server: "file:///tmp", channel: "stable", arch: "arm64"))
    }

    func testProcessArch() {
        XCTAssertTrue(["arm64", "x86_64"].contains(UpdateFeed.processArch))
    }

    func testFeedHeaders() {
        XCTAssertEqual(UpdateFeed.feedHeaders(accessToken: "abc"), ["Authorization": "Bearer abc"])
    }
}
