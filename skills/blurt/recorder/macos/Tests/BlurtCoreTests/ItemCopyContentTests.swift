import XCTest
@testable import BlurtCore

final class ItemCopyContentTests: XCTestCase {
    func testSnapWithSingleSentenceQuoteReturnsOriginalQuoteWithoutDuplication() {
        let md = """
        ---
        schema: 3
        id: IN-1
        title: "这个按钮点不动"
        source: {"type": "snap", "shot": 1}
        ---

        ## 原话

        > 这个按钮点不动。

        ## 截图

        ![](assets/u1/1.png)
        """
        let text = ItemCopyContent.extractText(title: "这个按钮点不动", markdown: md, sourceType: "snap", hasImages: true)
        XCTAssertEqual(text, "这个按钮点不动。")
    }

    func testSnapWithMultiLineAndTruncatedTitleReturnsFullQuote() {
        let longFirst = String(repeating: "测试文本", count: 25)
        let truncatedTitle = String(longFirst.prefix(79)) + "…"
        let fullQuote = longFirst + "\n第二行补充说明"
        let md = """
        ---
        schema: 3
        title: "\(truncatedTitle)"
        ---

        ## 原话

        > \(longFirst)
        > 第二行补充说明
        """
        let text = ItemCopyContent.extractText(title: truncatedTitle, markdown: md, sourceType: "snap", hasImages: true)
        XCTAssertEqual(text, fullQuote)
    }

    func testSnapWithEditedTitleIncludesBothTitleAndQuote() {
        let md = """
        ---
        schema: 3
        title: "支付弹窗 Bug"
        ---

        ## 原话

        > 点确认按钮没有任何反应
        """
        let text = ItemCopyContent.extractText(title: "支付弹窗 Bug", markdown: md, sourceType: "snap", hasImages: true)
        XCTAssertEqual(text, "支付弹窗 Bug\n\n点确认按钮没有任何反应")
    }

    func testBareSnapWithPlaceholderTitleReturnsNil() {
        let md = """
        ---
        schema: 3
        title: "截图 15:30"
        source: {"type": "snap", "shot": 1}
        ---

        ## 截图

        ![](assets/u1/1.png)
        """
        XCTAssertNil(ItemCopyContent.extractText(title: "截图 15:30", markdown: md, sourceType: "snap", hasImages: true))
        XCTAssertNil(ItemCopyContent.extractText(title: "Screenshot 09:05", markdown: md, sourceType: "snap", hasImages: true))
    }

    func testStructuredEnrichedItemKeepsCleanSectionsWithoutScreenshots() {
        let md = """
        ---
        schema: 3
        title: "Login button unresponsive"
        ---

        ## Said

        > Clicking login does nothing.

        ## Actual

        Nothing happens on click.

        ## Expected

        Form submits and navigates home.

        ## Screenshots

        ![](assets/u1/1.png)
        """
        let text = ItemCopyContent.extractText(title: "Login button unresponsive", markdown: md, sourceType: "recording", hasImages: true)
        XCTAssertEqual(text, """
        Login button unresponsive

        Said
        Clicking login does nothing.

        Actual
        Nothing happens on click.

        Expected
        Form submits and navigates home.
        """)
    }

    func testDeduplicatedFramePathsSkipsSnapUnmarkedOriginal() {
        let frames: [[String: Any]] = [
            ["path": "assets/u1/1.marked.png"],
            ["path": "assets/u1/2.png"],
            ["path": "assets/u1/3.png"],
        ]
        XCTAssertEqual(ItemCopyContent.deduplicatedFramePaths(frames, sourceType: "snap"), [
            "assets/u1/1.marked.png",
            "assets/u1/3.png",
        ])
        // Non-snap (recording) keeps all frames
        XCTAssertEqual(ItemCopyContent.deduplicatedFramePaths(frames, sourceType: "recording"), [
            "assets/u1/1.marked.png",
            "assets/u1/2.png",
            "assets/u1/3.png",
        ])
    }
}
