// Clean image + text payload for copying an item directly to the clipboard (like ⌘↩ on an ⌥A snap, without
// generating an agent handoff or changing item state).
//
// Pure Foundation: tested in BlurtCoreTests, used by CardExport.copy(items:) on macOS.
import Foundation

public enum ItemCopyContent {
    private static let imageHeadings: Set<String> = ["截图", "screenshots"]
    private static let quoteHeadings: Set<String> = ["原话", "said"]
    private static let titleTrimChars = CharacterSet(charactersIn: ".。;；,，:：、 ")

    /// Extract clean plain text from an item's title and `.md` contents:
    ///  • For a single-section `## 原话` / `## Said` item (typical ⌥A screenshot + note or voice note), strips
    ///    blockquote markers and avoids repeating the auto-derived title when the quote already starts with it.
    ///  • For structured/enriched items with multiple sections, keeps section headings as plain lines (no `## ` or `> `)
    ///    and omits `## 截图` / `## Screenshots` and inline `![...]` image lines.
    ///  • For a bare screenshot with no body and only an auto-generated placeholder title ("截图 15:30" /
    ///    "Screenshot 15:30"), returns nil so only the image is copied.
    public static func extractText(
        title: String,
        markdown: String?,
        sourceType: String? = nil,
        hasImages: Bool = false
    ) -> String? {
        let cleanTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let sections = parseSections(markdown: markdown)

        let raw: String?
        if sections.isEmpty {
            if hasImages, sourceType == "snap", isPlaceholderSnapTitle(cleanTitle) {
                raw = nil
            } else {
                raw = cleanTitle.isEmpty ? nil : cleanTitle
            }
        } else if sections.count == 1, sections[0].isQuote {
            let quote = sections[0].body
            if cleanTitle.isEmpty || quoteStartsWithTitle(quote: quote, title: cleanTitle) {
                raw = quote
            } else {
                raw = cleanTitle + "\n\n" + quote
            }
        } else if sections.count == 1, sections[0].heading == nil {
            let body = sections[0].body
            if cleanTitle.isEmpty || quoteStartsWithTitle(quote: body, title: cleanTitle) {
                raw = body
            } else {
                raw = cleanTitle + "\n\n" + body
            }
        } else {
            var blocks: [String] = []
            if !cleanTitle.isEmpty { blocks.append(cleanTitle) }
            if sections.count == 1, sections[0].body == cleanTitle {
                // Single non-quote section identical to the title: avoid repeating it.
            } else {
                for s in sections {
                    if let h = s.heading, !h.isEmpty {
                        blocks.append(h + "\n" + s.body)
                    } else {
                        blocks.append(s.body)
                    }
                }
            }
            raw = blocks.isEmpty ? nil : blocks.joined(separator: "\n\n")
        }

        guard let text = raw else { return nil }
        let collapsed = text.replacingOccurrences(of: "\n{3,}", with: "\n\n", options: .regularExpression)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return collapsed.isEmpty ? nil : collapsed
    }

    /// Frame paths to copy, in order. For a snap item (`source.type == "snap"`), `captures.py` stores both the
    /// annotated screenshot (`1.marked.png`) and its unmarked original (`2.png` or `1.png`) in `frames`; skip that
    /// duplicate unmarked original so copying matches ⌥A → ⌘↩ (annotated image only, plus any extra attached images).
    public static func deduplicatedFramePaths(_ frames: [[String: Any]], sourceType: String?) -> [String] {
        var skipIndex: Int? = nil
        if sourceType == "snap", frames.count >= 2,
           let p0 = frames[0]["path"] as? String, !p0.isEmpty,
           let p1 = frames[1]["path"] as? String, !p1.isEmpty,
           !hasFrameAnnotation(frames[1]),
           isSnapRawDuplicate(markedPath: p0, candidatePath: p1) {
            skipIndex = 1
        }
        var out: [String] = []
        for (idx, f) in frames.enumerated() where idx != skipIndex {
            if let p = f["path"] as? String, !p.isEmpty { out.append(p) }
        }
        return out
    }

    // MARK: helpers

    private struct Section {
        var heading: String?
        var isQuote: Bool
        var body: String
    }

    private static func parseSections(markdown: String?) -> [Section] {
        guard let md = markdown, !md.isEmpty else { return [] }
        let normalized = md.replacingOccurrences(of: "\r\n", with: "\n").replacingOccurrences(of: "\r", with: "\n")
        let body = stripFrontMatter(normalized)

        var out: [Section] = []
        var curHeading: String? = nil
        var curQuote = false
        var skipSection = false
        var curLines: [String] = []

        func flush() {
            guard !skipSection else { curLines = []; return }
            let processed: [String] = curLines.map { line in
                var s = unescapeHeading(line)
                if curQuote {
                    if s.hasPrefix("> ") { s = String(s.dropFirst(2)) }
                    else if s == ">" { s = "" }
                    else if s.hasPrefix(">") { s = String(s.dropFirst(1)) }
                }
                return s
            }
            let text = processed.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
            if !text.isEmpty {
                out.append(Section(heading: curHeading, isQuote: curQuote, body: text))
            }
            curLines = []
        }

        for line in body.components(separatedBy: "\n") {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if trimmed.hasPrefix("## ") {
                flush()
                let heading = String(trimmed.dropFirst(3)).trimmingCharacters(in: .whitespaces)
                let low = heading.lowercased()
                skipSection = imageHeadings.contains(low)
                curHeading = heading
                curQuote = quoteHeadings.contains(low)
                continue
            }
            if skipSection || trimmed.hasPrefix("![") { continue }
            curLines.append(line)
        }
        flush()
        return out
    }

    private static func stripFrontMatter(_ text: String) -> String {
        let lines = text.components(separatedBy: "\n")
        guard lines.first?.trimmingCharacters(in: .whitespaces) == "---" else { return text }
        for i in 1..<lines.count {
            if lines[i].trimmingCharacters(in: .whitespaces) == "---" {
                return lines[(i + 1)...].joined(separator: "\n")
            }
        }
        return text
    }

    private static func unescapeHeading(_ line: String) -> String {
        // store.py escapes lines starting with `\*## ` by adding one leading backslash
        var i = line.startIndex
        while i < line.endIndex, line[i] == "\\" { i = line.index(after: i) }
        if i > line.startIndex, line[i...].hasPrefix("## ") {
            return String(line.dropFirst())
        }
        return line
    }

    private static func quoteStartsWithTitle(quote: String, title: String) -> Bool {
        var base = title.trimmingCharacters(in: .whitespacesAndNewlines)
        if base.hasSuffix("…") { base = String(base.dropLast()) }
        else if base.hasSuffix("...") { base = String(base.dropLast(3)) }
        base = base.trimmingCharacters(in: titleTrimChars)
        guard !base.isEmpty else { return true }
        return quote.trimmingCharacters(in: .whitespacesAndNewlines).hasPrefix(base)
    }

    private static func isPlaceholderSnapTitle(_ title: String) -> Bool {
        let pattern = #"^(截图|Screenshot) \d{2}:\d{2}$"#
        return title.range(of: pattern, options: .regularExpression) != nil
    }

    private static func hasFrameAnnotation(_ frame: [String: Any]) -> Bool {
        for key in ["caption", "text", "note"] {
            if let s = frame[key] as? String, !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return true
            }
        }
        return false
    }

    private static func isSnapRawDuplicate(markedPath: String, candidatePath: String) -> Bool {
        let mName = URL(fileURLWithPath: markedPath).lastPathComponent
        let cName = URL(fileURLWithPath: candidatePath).lastPathComponent
        guard let mRange = mName.range(of: ".marked."), !cName.contains(".marked.") else { return false }
        let mStem = String(mName[..<mRange.lowerBound])
        let mExt = String(mName[mRange.upperBound...]).lowercased()
        let cURL = URL(fileURLWithPath: cName)
        let cStem = cURL.deletingPathExtension().lastPathComponent
        let cExt = cURL.pathExtension.lowercased()
        guard mExt == cExt else { return false }
        if cStem == mStem { return true }
        if let mNum = Int(mStem), let cNum = Int(cStem), cNum == mNum + 1 { return true }
        return false
    }
}
