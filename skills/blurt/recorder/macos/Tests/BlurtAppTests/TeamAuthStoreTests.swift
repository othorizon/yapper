import XCTest
import Foundation
@testable import BlurtApp

@MainActor
final class TeamAuthStoreTests: XCTestCase {
    private func directSession() -> URLSession {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.connectionProxyDictionary = [:]
        return URLSession(configuration: cfg)
    }

    func testLoopbackListenerBindsOnMainActorAndIgnoresNonCallbackPaths() async throws {
        let (port, codeFuture, cancel) = try TeamAuthStore.startLoopbackListener(
            expectedState: "st_expected",
            timeoutSeconds: 10
        )
        defer { cancel() }
        XCTAssertGreaterThan(port, 0)

        let session = directSession()

        let faviconURL = URL(string: "http://127.0.0.1:\(port)/favicon.ico")!
        let (_, faviconResp) = try await session.data(from: faviconURL)
        XCTAssertEqual((faviconResp as? HTTPURLResponse)?.statusCode, 404)

        let callbackURL = URL(string: "http://127.0.0.1:\(port)/callback?code=blt_dc_ok&state=st_expected")!
        let (_, cbResp) = try await session.data(from: callbackURL)
        XCTAssertEqual((cbResp as? HTTPURLResponse)?.statusCode, 200)

        let code = try await codeFuture.value
        XCTAssertEqual(code, "blt_dc_ok")
    }

    func testLoopbackListenerCancelResolvesImmediately() async throws {
        let (port, codeFuture, cancel) = try TeamAuthStore.startLoopbackListener(
            expectedState: "st_cancel",
            timeoutSeconds: 30
        )
        XCTAssertGreaterThan(port, 0)
        cancel()

        do {
            _ = try await codeFuture.value
            XCTFail("Expected CancellationError")
        } catch is CancellationError {
            // expected
        }
    }
}
