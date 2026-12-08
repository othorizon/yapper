// Standalone native video player window (macOS): plays item clips and owner-only original recordings via AVKit
// directly (file:// or presigned https://), bypassing WKWebView and its cross-display WebCoreFullScreenWindow black
// screen on macOS Sonoma 14.5 (docs/design/video-playback.md).
import AppKit
import AVFoundation
import AVKit
import CoreMedia

struct VideoPlayerSibling {
    let uid: String
    let id: String
    let title: String
    let start: Double
    let end: Double?
    let discarded: Bool
}

struct VideoPlayerRequest {
    let localURL: URL?
    let fileID: String?
    let kind: String
    let time: Double?
    let title: String?
    let fullscreen: Bool
    let siblings: [VideoPlayerSibling]
}

final class VideoPlayerWindowController: NSWindowController, NSWindowDelegate, NSToolbarDelegate {
    static let shared = VideoPlayerWindowController()

    private static let toolbarID = NSToolbar.Identifier("yapper.video.toolbar")
    private static let itemsToolbarID = NSToolbarItem.Identifier("yapper.video.items")
    private static let defaultSize = NSSize(width: 960, height: 540)
    private static let minWindowSize = NSSize(width: 400, height: 240)

    private let player = AVPlayer()
    private let playerView = AVPlayerView()
    private let overlayBox = NSStackView()
    private let statusLabel = NSTextField(labelWithString: "")
    private let retryButton = NSButton(title: "", target: nil, action: nil)

    private var currentRequest: VideoPlayerRequest?
    private var currentSiblings: [VideoPlayerSibling] = []
    private var loadTask: Task<Void, Never>?
    private var statusObserver: NSKeyValueObservation?
    private var failObserver: NSObjectProtocol?
    private var presignRetries = 0
    private var pendingFullScreen = false
    private var inFullScreenTransition = false

    private init() {
        let w = NSWindow(
            contentRect: NSRect(origin: .zero, size: Self.defaultSize),
            styleMask: [.titled, .closable, .miniaturizable, .resizable],
            backing: .buffered,
            defer: false
        )
        w.isReleasedWhenClosed = false
        w.minSize = Self.minWindowSize
        w.collectionBehavior = [.fullScreenPrimary]
        w.backgroundColor = .black
        w.title = T("video.window.title")
        super.init(window: w)
        w.delegate = self

        let root = NSView(frame: NSRect(origin: .zero, size: Self.defaultSize))
        root.wantsLayer = true
        root.layer?.backgroundColor = NSColor.black.cgColor

        // Window-level fullscreen (.fullScreenPrimary) owns the fullscreen Space so AVKit's own fullscreen window
        // never competes with it; users have the green button, ⌃⌘F, and our Full Screen button.
        playerView.controlsStyle = .floating
        playerView.showsFullScreenToggleButton = false
        playerView.allowsPictureInPicturePlayback = false
        playerView.player = player
        playerView.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(playerView)

        statusLabel.font = .systemFont(ofSize: 13, weight: .medium)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.alignment = .center

        retryButton.title = T("video.window.retry")
        retryButton.bezelStyle = .rounded
        retryButton.target = self
        retryButton.action = #selector(retryLoad)

        overlayBox.orientation = .vertical
        overlayBox.alignment = .centerX
        overlayBox.spacing = 10
        overlayBox.addArrangedSubview(statusLabel)
        overlayBox.addArrangedSubview(retryButton)
        overlayBox.translatesAutoresizingMaskIntoConstraints = false
        overlayBox.isHidden = true
        root.addSubview(overlayBox)

        NSLayoutConstraint.activate([
            playerView.leadingAnchor.constraint(equalTo: root.leadingAnchor),
            playerView.trailingAnchor.constraint(equalTo: root.trailingAnchor),
            playerView.topAnchor.constraint(equalTo: root.topAnchor),
            playerView.bottomAnchor.constraint(equalTo: root.bottomAnchor),
            overlayBox.centerXAnchor.constraint(equalTo: root.centerXAnchor),
            overlayBox.centerYAnchor.constraint(equalTo: root.centerYAnchor),
        ])

        w.contentView = root
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) not supported") }

    func open(_ req: VideoPlayerRequest, anchorWindow: NSWindow?) {
        guard let w = window else { return }
        cancelPlaybackTasks()
        currentRequest = req
        currentSiblings = req.siblings
        presignRetries = 0
        hideOverlay()

        let title = (req.title?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
        w.title = title ?? T("video.window.title")
        updateToolbar(for: req.siblings)

        let wasVisible = w.isVisible
        let isFullScreen = w.styleMask.contains(.fullScreen)
        if !wasVisible {
            let screen = anchorWindow?.screen ?? NSScreen.main
            placeWindow(w, contentSize: Self.defaultSize, on: screen)
        } else if !isFullScreen, let targetScreen = anchorWindow?.screen, w.screen != targetScreen {
            // Move onto the main window's current screen before entering fullscreen so the Space opens on that display.
            placeWindow(w, contentSize: w.contentLayoutRect.size, on: targetScreen)
        }

        w.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)

        if req.fullscreen && !isFullScreen && !inFullScreenTransition {
            pendingFullScreen = true
            DispatchQueue.main.async { [weak self] in
                self?.triggerPendingFullScreenIfReady()
            }
        } else {
            pendingFullScreen = false
        }

        startLoading(req, seekTo: req.time)
    }

    func closeWindow() {
        cancelPlaybackTasks()
        pendingFullScreen = false
        player.pause()
        player.replaceCurrentItem(with: nil)
        currentRequest = nil
        currentSiblings = []
        if let w = window, w.isVisible {
            w.close()
        }
    }

    // MARK: Asset loading & 10-min presign refresh

    private func startLoading(_ req: VideoPlayerRequest, seekTo: Double?) {
        if let local = req.localURL, FileManager.default.fileExists(atPath: local.path) {
            let asset = AVURLAsset(url: local)
            attachAsset(asset, seekTo: seekTo)
            return
        }
        guard let fid = req.fileID, !fid.isEmpty else {
            showOverlay(T("video.window.load_failed"), canRetry: false)
            return
        }
        showOverlay(T("video.window.loading"), canRetry: false)
        loadTask = Task { [weak self] in
            do {
                let info = try await TeamAPI.presignDownload(fileID: fid)
                guard !Task.isCancelled else { return }
                guard let url = URL(string: info.downloadURL) else {
                    await MainActor.run { self?.showOverlay(T("video.window.load_failed"), canRetry: true) }
                    return
                }
                var opts: [String: Any] = [:]
                if #available(macOS 14.0, *) {
                    let ct = info.contentType.lowercased()
                    if ct.isEmpty || ct == "application/octet-stream" {
                        opts[AVURLAssetOverrideMIMETypeKey] = "video/mp4"
                    }
                }
                let asset = AVURLAsset(url: url, options: opts.isEmpty ? nil : opts)
                await MainActor.run {
                    guard let self, !Task.isCancelled else { return }
                    self.hideOverlay()
                    self.attachAsset(asset, seekTo: seekTo)
                }
            } catch {
                guard !Task.isCancelled else { return }
                await MainActor.run { self?.showOverlay(T("video.window.load_failed"), canRetry: true) }
            }
        }
    }

    private func attachAsset(_ asset: AVURLAsset, seekTo: Double?) {
        clearItemObservers()
        let item = AVPlayerItem(asset: asset)
        statusObserver = item.observe(\.status, options: [.new]) { [weak self] observed, _ in
            guard observed.status == .failed else { return }
            DispatchQueue.main.async { self?.handlePlaybackFailure() }
        }
        failObserver = NotificationCenter.default.addObserver(
            forName: .AVPlayerItemFailedToPlayToEndTime,
            object: item,
            queue: .main
        ) { [weak self] _ in
            self?.handlePlaybackFailure()
        }

        player.replaceCurrentItem(with: item)
        if let t = seekTo, t.isFinite, t > 0 {
            let target = CMTime(seconds: t, preferredTimescale: 600)
            player.seek(to: target, toleranceBefore: .zero, toleranceAfter: .zero) { [weak self] _ in
                DispatchQueue.main.async { self?.player.play() }
            }
        } else {
            player.play()
        }

        // Refit windowed aspect ratio once video track dimensions load (never resize while in fullscreen).
        loadTask = Task { [weak self] in
            guard let tracks = try? await asset.load(.tracks),
                  let videoTrack = tracks.first(where: { $0.mediaType == .video }),
                  let (naturalSize, transform) = try? await videoTrack.load(.naturalSize, .preferredTransform),
                  !Task.isCancelled else { return }
            let box = naturalSize.applying(transform)
            let w = abs(box.width), h = abs(box.height)
            guard w > 0, h > 0 else { return }
            await MainActor.run {
                self?.fitWindowToVideoAspect(NSSize(width: w, height: h))
            }
        }
    }

    private func handlePlaybackFailure() {
        guard let req = currentRequest else { return }
        // Server presigned URLs expire after 10 min: refresh transparently and seek back to the saved position.
        if let fid = req.fileID, !fid.isEmpty, presignRetries < 2 {
            presignRetries += 1
            let resumeAt = player.currentTime().seconds
            let target = (resumeAt.isFinite && resumeAt > 0) ? resumeAt : req.time
            cancelPlaybackTasks()
            let cloudOnly = VideoPlayerRequest(
                localURL: nil,
                fileID: fid,
                kind: req.kind,
                time: target,
                title: req.title,
                fullscreen: false,
                siblings: req.siblings
            )
            startLoading(cloudOnly, seekTo: target)
            return
        }
        showOverlay(T("video.window.load_failed"), canRetry: req.fileID != nil)
    }

    @objc private func retryLoad() {
        guard let req = currentRequest else { return }
        presignRetries = 0
        cancelPlaybackTasks()
        startLoading(req, seekTo: req.time)
    }

    private func fitWindowToVideoAspect(_ natural: NSSize) {
        guard let w = window, !w.styleMask.contains(.fullScreen), !inFullScreenTransition else { return }
        let ratio = natural.width / natural.height
        guard ratio.isFinite, ratio > 0.1, ratio < 10 else { return }
        w.contentAspectRatio = natural

        let visible = (w.screen ?? NSScreen.main)?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let maxW = max(Self.minWindowSize.width, visible.width * 0.78)
        let maxH = max(Self.minWindowSize.height, visible.height * 0.78)
        var targetW = min(natural.width, maxW)
        var targetH = targetW / ratio
        if targetH > maxH {
            targetH = maxH
            targetW = targetH * ratio
        }
        if targetW < Self.minWindowSize.width {
            targetW = Self.minWindowSize.width
            targetH = min(maxH, max(Self.minWindowSize.height, targetW / ratio))
        }
        if targetH < Self.minWindowSize.height {
            targetH = Self.minWindowSize.height
            targetW = min(maxW, max(Self.minWindowSize.width, targetH * ratio))
        }

        let oldFrame = w.frame
        let newContent = NSSize(width: round(targetW), height: round(targetH))
        var newFrame = w.frameRect(forContentRect: NSRect(origin: .zero, size: newContent))
        newFrame.origin.x = round(oldFrame.midX - newFrame.width / 2)
        newFrame.origin.y = round(oldFrame.midY - newFrame.height / 2)
        newFrame.origin.x = min(max(newFrame.origin.x, visible.minX), max(visible.minX, visible.maxX - newFrame.width))
        newFrame.origin.y = min(max(newFrame.origin.y, visible.minY), max(visible.minY, visible.maxY - newFrame.height))
        w.setFrame(newFrame, display: true, animate: false)
    }

    private func placeWindow(_ w: NSWindow, contentSize: NSSize, on screen: NSScreen?) {
        let visible = (screen ?? NSScreen.main)?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let clamped = NSSize(
            width: min(max(contentSize.width, Self.minWindowSize.width), visible.width * 0.85),
            height: min(max(contentSize.height, Self.minWindowSize.height), visible.height * 0.85)
        )
        var frame = w.frameRect(forContentRect: NSRect(origin: .zero, size: clamped))
        frame.origin.x = round(visible.midX - frame.width / 2)
        frame.origin.y = round(visible.midY - frame.height / 2)
        w.setFrame(frame, display: false)
    }

    // MARK: Session timeline toolbar menu (original recordings)

    private func updateToolbar(for siblings: [VideoPlayerSibling]) {
        guard let w = window else { return }
        if siblings.isEmpty {
            w.toolbar = nil
            return
        }
        let tb = NSToolbar(identifier: Self.toolbarID)
        tb.delegate = self
        tb.displayMode = .iconAndLabel
        tb.allowsUserCustomization = false
        w.toolbar = tb
        w.toolbarStyle = .unifiedCompact
    }

    func toolbarAllowedItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        [.flexibleSpace, Self.itemsToolbarID]
    }

    func toolbarDefaultItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        [.flexibleSpace, Self.itemsToolbarID]
    }

    func toolbar(_ toolbar: NSToolbar, itemForItemIdentifier itemIdentifier: NSToolbarItem.Identifier, willBeInsertedIntoToolbar flag: Bool) -> NSToolbarItem? {
        guard itemIdentifier == Self.itemsToolbarID else { return nil }
        let item = NSMenuToolbarItem(itemIdentifier: itemIdentifier)
        item.title = T("video.window.items")
        item.label = T("video.window.items")
        item.image = NSImage(systemSymbolName: "list.bullet", accessibilityDescription: T("video.window.items"))
        item.showsIndicator = true
        let menu = NSMenu(title: T("video.window.items"))
        for (idx, sib) in currentSiblings.enumerated() {
            let span: String
            if let end = sib.end {
                span = "\(Self.clock(sib.start))–\(Self.clock(end))"
            } else {
                span = Self.clock(sib.start)
            }
            let label = sib.title.isEmpty ? span : "\(span)  \(sib.title)"
            let mi = NSMenuItem(title: label, action: #selector(seekToSibling(_:)), keyEquivalent: "")
            mi.target = self
            mi.tag = idx
            if sib.discarded {
                mi.attributedTitle = NSAttributedString(
                    string: label,
                    attributes: [.foregroundColor: NSColor.secondaryLabelColor, .strikethroughStyle: NSUnderlineStyle.single.rawValue]
                )
            }
            menu.addItem(mi)
        }
        item.menu = menu
        return item
    }

    @objc private func seekToSibling(_ sender: NSMenuItem) {
        guard currentSiblings.indices.contains(sender.tag) else { return }
        let start = max(0, currentSiblings[sender.tag].start)
        let target = CMTime(seconds: start, preferredTimescale: 600)
        player.seek(to: target, toleranceBefore: .zero, toleranceAfter: .zero) { [weak self] _ in
            DispatchQueue.main.async { self?.player.play() }
        }
    }

    private static func clock(_ sec: Double) -> String {
        let total = max(0, Int(sec.rounded(.down)))
        let h = total / 3600
        let m = (total % 3600) / 60
        let s = total % 60
        return h > 0 ? String(format: "%d:%02d:%02d", h, m, s) : String(format: "%d:%02d", m, s)
    }

    // MARK: NSWindowDelegate

    private func triggerPendingFullScreenIfReady() {
        guard pendingFullScreen, let w = window, w.isVisible, !w.styleMask.contains(.fullScreen), !inFullScreenTransition else { return }
        pendingFullScreen = false
        w.toggleFullScreen(nil)
    }

    func windowDidBecomeKey(_ notification: Notification) {
        triggerPendingFullScreenIfReady()
    }

    func windowWillEnterFullScreen(_ notification: Notification) {
        inFullScreenTransition = true
        pendingFullScreen = false
    }

    func windowDidEnterFullScreen(_ notification: Notification) {
        inFullScreenTransition = false
    }

    func windowWillExitFullScreen(_ notification: Notification) {
        inFullScreenTransition = true
    }

    func windowDidExitFullScreen(_ notification: Notification) {
        inFullScreenTransition = false
    }

    func windowWillClose(_ notification: Notification) {
        cancelPlaybackTasks()
        pendingFullScreen = false
        inFullScreenTransition = false
        player.pause()
        player.replaceCurrentItem(with: nil)
    }

    // MARK: Helpers

    private func cancelPlaybackTasks() {
        loadTask?.cancel()
        loadTask = nil
        clearItemObservers()
    }

    private func clearItemObservers() {
        statusObserver?.invalidate()
        statusObserver = nil
        if let obs = failObserver {
            NotificationCenter.default.removeObserver(obs)
            failObserver = nil
        }
    }

    private func showOverlay(_ text: String, canRetry: Bool) {
        statusLabel.stringValue = text
        retryButton.isHidden = !canRetry
        overlayBox.isHidden = false
    }

    private func hideOverlay() {
        overlayBox.isHidden = true
    }
}
