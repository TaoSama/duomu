import Foundation
import XCTest

final class ForegroundPerformanceTests: XCTestCase {
    // The UIKit app target is built separately by Xcode. Check the integration sites
    // from SwiftPM so these regressions also run on the hosted macOS test step.
    private func appSource(_ name: String) throws -> String {
        let ios = (0..<5).reduce(URL(fileURLWithPath: #filePath)) { path, _ in
            path.deletingLastPathComponent()
        }
        return try String(contentsOf: ios.appendingPathComponent("Duomu/\(name).swift"), encoding: .utf8)
    }

    func testSharedSurfacePublicationDoesNotWriteOnMainActor() throws {
        let source = try appSource("AppState+Session")
        let publish = try XCTUnwrap(source.range(of: "func persistAndPublishSurfaces("))
        XCTAssertFalse(source[publish.lowerBound...].contains("snapshotStore.save(snapshot)"),
                       "Foreground publication synchronously writes the shared snapshot on MainActor")
    }

    func testConfirmedDecisionActionsDoNotAwaitDashboardRefresh() throws {
        let source = try appSource("AppState+Decisions")
        let start = try XCTUnwrap(source.range(of: "func cancelAutoPick("))
        let end = try XCTUnwrap(source.range(of: "func pollAutoPickReceipts("))
        let cancellation = source[start.upperBound..<end.lowerBound]
        let confirmed = try XCTUnwrap(cancellation.range(of: "return true"))
        XCTAssertFalse(source[..<start.lowerBound].contains("await syncNow(") ||
                       cancellation[..<confirmed.lowerBound].contains("await syncNow("),
                       "A successful decision or cancellation waits for a dashboard refresh before returning")
    }

    func testForegroundStreamDoesNotTreatEveryPayloadAsFullRefresh() throws {
        let source = try appSource("AppState+Sync")
        XCTAssertFalse(source.contains("if event.type != \"ping\" || recoveredFromOffline"),
                       "The SSE loop discards every dashboard payload and requests a full refresh")
    }
}
