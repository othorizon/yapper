# Video Playback & Standalone Window

Inline playback of item clips (`clip.mp4`) and owner-only original recordings (`recording.mp4`) lives in
`web/packages/review/src/ui/Stage.tsx`, while standalone window playback is provided natively by each desktop host:

- **macOS (`BlurtApp`)**: `NSWindow` + `AVKit.AVPlayerView` (`MainWindow/VideoPlayerWindow.swift`)
- **Windows / Linux (`blurt-desktop` Tauri)**: reusable `video` `WebviewWindow` (`apps/desktop/src-tauri/src/video.rs` + `web/apps/desktop/src/video/VideoWindow.tsx`)

## Why WKWebView element fullscreen is off on macOS

### Repro matrix (2026-12-08)

| Environment | Setup | Result |
|---|---|---|
| Cloud Mac (`nomac`), macOS 26.6.2 (25G83), single virtual display | `yapper-app://`, `drawsBackground = false`, `isElementFullscreenEnabled = true`, clip & orig, `win-fs`, `.accessory`, `mode=review` | Always bright (`400/400` non-black) |
| M2 Pro, macOS Sonoma 14.5 (23F79, WebKit 618), standalone Swift harness, single display | 6 modes (`baseline`, `draws-bg-false`, `scheme`, `css`, `yapper-stack`, `avkit`), 2× consecutive fullscreens + `<video>` DOM replacement | Always bright (`2304/2304`) |
| M2 Pro, macOS Sonoma 14.5, real `Yapper.app` (single display after fresh restart) | Built-in Liquid Retina XDR (`1512×982`), 2× consecutive fullscreens (`13:11`) | Bright; `0` `Invalid display` logs |
| M2 Pro, macOS Sonoma 14.5, real `Yapper.app` (**two displays**: built-in Retina + external 1080p `P27FBB-RA`) | Move `Yapper.app` between displays and enter `<video controls>` fullscreen (`10:32`, `11:37`, manual repro) | **Audio plays, video black** |

### Log signatures during failure

- `WebCoreFullScreenWindow` is reused across fullscreen transitions in the same process.
- `com.apple.WebKit.GPU` repeatedly logs `Invalid display 0x00000000` (5× at `10:32:19`, 16+× at `11:37:33–49`) and AppKit logs `Full screen content controller: display characteristics have changed`.
- In the `10:32` failure, `VMC` kept decoding 172–180 frames/s at `rate: 1.00`, yet `P/GO` never received fullscreen `kFigPlayerProperty_ClosedCaptionLayerBoundsUpdate` (`1512×830`) across 3 consecutive fullscreen entries.

### Native AVKit & WKWebView spike (Sonoma 14.5 dual-display M2 Pro, 2026-12-08)

1. **`AVPlayerView` window-level fullscreen across displays** (`.fullScreenPrimary`, `showsFullScreenToggleButton = false`, 48×48 center pixel sampling after 2 s):
   - ① External `P27FBB-RA` (t = 3.48 s): **2304 / 2304 (100%)**
   - ② Built-in Retina (t = 7.42 s): **2304 / 2304 (100%)**
   - ③ External `P27FBB-RA` (t = 11.45 s): **2304 / 2304 (100%)**
   - Rate `1.0` throughout; `0` `Invalid display` logs in the native process.
2. **`WKWebView` with `isElementFullscreenEnabled = false`**:
   - Top-left `↖↘` fullscreen button disappears completely from `<video controls>`.
   - No PiP button appears (`webkitSupportsPresentationMode('picture-in-picture') === false`), so `disablePictureInPicture` is unnecessary.

## Architecture decisions

1. **Disable WKWebView element fullscreen on all macOS versions** (`WebHostController.swift`): one code path across Sonoma and newer macOS; inline `<video controls>` stays untouched for quick inline preview, while **Open in New Window** and **Full Screen** in the existing tool rows (`att-tools`, `Caption`, `OriginalRecordingBar` header) call `host.openVideo`.
2. **Window-level fullscreen on macOS (`VideoPlayerWindow.swift`)**: `NSWindow` owns `.fullScreenPrimary` and `AVPlayerView` sets `showsFullScreenToggleButton = false` so AVKit's own fullscreen window never fights the NSWindow fullscreen Space. Exiting fullscreen leaves the user in the resizable standalone window.
3. **macOS activation policy, sign-out, and shortcuts**: `MainWindowController` closes `VideoPlayerWindowController.shared` in `windowWillClose` (before switching back to `.accessory`) and in `syncAuthGate` on sign-out (owner-only recordings must not outlive sign-out). `validateMenuItem` disables main-window-targeted menu bar shortcuts (`⌘K`, `⌘F`, `⌘0–9`, `⌘N`, `⇧⌘N`) when `NSApp.keyWindow !== window` so they never jump Spaces out of a fullscreen video.
4. **Path security & 10-minute presign refresh**: `openVideo` never accepts scheme URLs (`yapper-app://`). Local `path` values are verified through `SchemeHandler.locate(_:session:)` on macOS and `state.docs.listed` / `asset_protocol_scope` on Windows. Because server presigned download URLs expire after 10 minutes (`server/internal/storage/service.go`), both `VideoPlayerWindow.swift` and `VideoWindow.tsx` watch playback failure, re-presign via `fileId`, and seek back to the current timestamp (with `AVURLAssetOverrideMIMETypeKey = "video/mp4"` on macOS 14+ for `application/octet-stream` objects).
5. **Drag overlay exclusion (`Stage.tsx`)**: video `.shot` wrappers omit `data-rel` so macOS `DragOverlay` never hijacks video scrubbing or controls; the `.th.vid` strip chip keeps `data-rel` for drag-out.
6. **Windows WebView2 element fullscreen sync (`mainwin.rs`, `video.rs`)**: `wry 0.57` does not handle `ContainsFullScreenElementChanged`. `mainwin::sync_element_fullscreen` registers `ContainsFullScreenElementChangedEventHandler` once per `WebviewWindow` (`main` and `video`) and dispatches `set_fullscreen` via `app.run_on_main_thread`. `mainwin::changed` skips saving the window frame while `w.is_fullscreen()` is true (both at entry and inside the 600 ms debounce thread).
