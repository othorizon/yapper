// Captures outside a recording (docs/design/next-round.md K7): ⌥A stills, ⌥V voice notes, and (optionally) the
// system's own screenshots. Each one is a line in the current store's open shots batch, <store>/sessions/<ts>-shots/.
//
// v0.7 token diet — an agent runs only when the user asks for one, once per batch:
//  • a current project is set and the capture has a note (typed, or spoken and transcribed here) → it is filed
//    straight away by captures.py, no agent, no tokens: it flies up, a thread reels it into the island, and the island
//    says where it went ("Filed to ordo-platform · OP-14 · Change" — Change picks another project: Refile.swift). The
//    item carries `enrich: pending` for a later AI fill-in.
//  • v0.9: with a project, a capture without a note is filed there too ("Screenshot 14:32") — the island said "Goes to
//    <project>" and the guide promises every capture goes straight in. Only a spoken note whose words couldn't be had
//    hangs as a card, remembering its project ("intended_project"): Retry files it there (BlurtCore CaptureRoute).
//  • no current project (the user picked none; Blurt never guesses one) → it hangs from the island on a thread, as a
//    card, until the user drags it — or its ⌘-click selection — onto a project in the island (filed there the same
//    way, no agent), onto "Unassigned", picks Move To ▸ in its menu, or has the cards organized: "Organize" (into the
//    current project when there is one; otherwise into Unassigned, the run suggesting a project per item that the
//    user accepts with a click) — one agent run per batch with the cards' processing model (the cheapest).
//  • v0.9-next: a snap with a note is marked up in place — the picture freezes where it was taken (InkStage), the pen
//    on it, the bubble beside it; it becomes a card (or is filed) only when the note is done, flying up from there.
//    Until then it is not among `cards`. The bubble's "Goes to X" chip retargets it (`retarget`).
//  • Esc in the note bubble clears what was typed first, then discards the capture (Trash, with Undo for 5 s, as a voice
//    note's); ⏎ keeps it without a note.
//  • Screen Recording missing → the snap doesn't open the picker: the island says so, Open Settings starts the guide.
//    macOS says it is on but ScreenCaptureKit refuses (an older build's grant) → "re-allow Screen Recording", the guide
//    in its re-add form (BlurtCore ScreenGrant). A recording asks the same way (ScreenHelp; no alert).
//  • quitting (App.applicationShouldTerminate → prepareForQuit) saves the open note, finishes a voice note, waits a
//    moment for words and filings, and flushes shots.jsonl; what still waits is picked up at the next launch (restore).
//  • Delete / Delete All on cards: no question, "Deleted · Undo" for 5 s; the files stay until then (CardDelete).
//  • a project whose folder can't be found (moved, renamed, on a drive that isn't there) takes nothing: captures go
//    to Unassigned meanwhile (`target`: ProjectStore.captureTarget), and filing into it — Move To ▸, VoiceOver's
//    "Move to X", a drop on the island, the note's "Goes to" chip, Organize — is refused before anything is written
//    (`keepAsCards`); captures.py refuses too (folder_missing) and never makes the old folder again. The island
//    offers Locate… (MissingFolder), and the same project found again takes the cards kept back from it.
//  • Recording & Items off (v1.0.23, BlurtCore Capabilities): projects and items are its — so every capture is a
//    card, kept in the Unassigned store (`target`), whatever project was current before; nothing is filed, moved or
//    organized (`settled`, `assign`, `handToAI`, `retarget` do nothing), and nothing about a project is ever asked or
//    said. Cards off: the cards stay in their batches here and just don't hang (HangingCards.refresh).
// Agent runs go through AppEnvironment.process(session, captures, project) — AgentHub's process jobs (K4).
//
// ⌥A while recording (BA-60…66, 2026-10-31) is the same snap as everywhere else — the picker, the in-place note
// (typed, or said: the note's mic and the recording's both hear the voice), a card on the thread — and the recording
// goes on (the snap flow is in the video). The capture belongs to the take: it is written into the recording's
// session (shots/NNN.png, shots.jsonl with `t` = video time, a "snap" line in events.jsonl), so the organizing run
// makes an item of it with its note; it is not filed on its own. Its card hangs while the take runs (no Move To /
// Organize: it goes with the recording) and leaves the thread when the take ends.

import AppKit
import BlurtCore
import Carbon.HIToolbox

/// One spelling for a folder however it was reached (/tmp vs /private/tmp, symlinks): realpath when it exists.
func canonicalPath(_ u: URL) -> String {
    guard let r = realpath(u.path, nil) else { return u.standardizedFileURL.path }
    defer { free(r) }
    return String(cString: r)
}

/// A snap batch: a -shots folder, or snaps with no video — unless meta.json says it's a recording whose video was
/// deleted (VideoRetention.stamp).
func isShotsSession(_ dir: URL) -> Bool {
    dir.lastPathComponent.hasSuffix("-shots") || FileManager.default.fileExists(atPath: dir.appendingPathComponent("shots.jsonl").path)
        && !FileManager.default.fileExists(atPath: dir.appendingPathComponent("recording.mp4").path) && !VideoRetention.isRecording(dir)
}

/// The prompt for an unattended run on a shots session (nil for recordings: App.process keeps its own).
func shotsPrompt(_ dir: URL) -> String? {
    guard isShotsSession(dir) else { return nil }
    return Loc.t("capture.prompt.shots", table: "Capture", dir.path)
}

final class Snapper {
    var prevApp: NSRunningApplication?
    var app: App? { NSApp.delegate as? App }
    private var open: [String: ShotBatch] = [:]          // store path → its collecting -shots batch (StoreFolders.batchKey)
    private(set) var cardBatches: [ShotBatch] = []       // batches with cards still hanging
    private var collectTimer: Timer?
    private var collectSeen = Set<String>()

    /// Every card, oldest first (a snap still being marked up in place is not a card yet: it hangs once it is done).
    var cards: [Shot] {
        let staged = InkStage.shared.shot
        let taken = (takeBatch?.live ?? []).filter { $0.hangs && $0.taken == nil && $0 !== staged }
        return (cardBatches.flatMap { $0.live.filter { $0.isCard && $0 !== staged } } + taken).sorted { ($0.wall, $0.n) < ($1.wall, $1.n) }
    }

    /// The recording's captures while a take runs: ⌥A snaps go there (and hang as cards until the take ends).
    private(set) var takeBatch: ShotBatch?
    private weak var take: Recorder?

    // MARK: entry points

    /// ⌥A. While a note is open: save it, then take the next shot. While recording: the same snap, into the take
    /// (the recording goes on).
    func hotkey() {
        guard let app = app, app.resident else { return }
        if app.picker != nil { return }
        // ⌥C's crosshair is up: one screen picker at a time (as ⌥C refuses while this one is up)
        if ScreenTextCopy.shared.picking { emit(["event": "snap_refused", "why": "text_picker"]); return }
        if NoteBubble.shared.isOpen { NoteBubble.shared.commit() }
        if let r = app.rec {
            guard r.sessionStart.isValid, !r.stopping, r.snaps != nil else { return }
            return pick(take: r)
        }
        guard !app.busy else { return }
        ProjectRouting.shared.syncFront()
        pick()
    }

    // MARK: a take's snaps

    /// The take is stopping: a note still open on one of its snaps is saved now (it goes with the recording), a picker
    /// opened for it closes.
    func takeStopping() {
        guard takeBatch != nil else { return }
        if let s = NoteBubble.shared.shot, s.batch === takeBatch { NoteBubble.shared.commit() }
        if let p = app?.picker, p.snapMode { p.finish(false) }
    }

    /// The take's files are closed: its snaps' words that are still coming are waited for (at most `cap` seconds), so
    /// the organizing run reads them, then `then`; the take's cards leave the thread.
    func takeEnded(cap: Double = 8, _ then: @escaping () -> Void) {
        guard let b = takeBatch else { return then() }
        var done = false
        let finish = { [weak self] in
            guard !done else { return }
            done = true
            b.sync {
                self?.takeBatch = nil
                self?.take = nil
                hanging.refresh()
                then()
            }
        }
        let need = b.live.filter { $0.hangs && $0.needsWords }
        emit(["event": "take_snaps_end", "snaps": b.live.filter(\.hangs).count, "waiting_words": need.count])
        words(for: need, then: finish)
        DispatchQueue.main.asyncAfter(deadline: .now() + cap) { finish() }
    }

    func rememberFrontApp() {
        if let f = NSWorkspace.shared.frontmostApplication, f.processIdentifier != getpid() { prevApp = f }
    }

    func restoreFocus() {
        if let p = prevApp, !p.isTerminated { p.activate() }
    }

    /// `take`: a recording runs — the snap goes into it, and the app stays busy with the recording, not the picker.
    func pick(preselect: CGRect? = nil, take: Recorder? = nil) {
        guard let app = app else { return }
        // no Screen Recording: say so before an area is dragged for nothing
        guard Snapper.screenAllowed else {
            emit(["event": "snap_failed", "screen_recording": false, "stage": "picker"])
            return ScreenHelp.show(.snap, grant: .missing)
        }
        rememberFrontApp()
        if take == nil { app.busy = true }
        let p = PickerController()
        p.snapMode = true
        emit(["event": "snap_pick", "in_take": take != nil])
        p.onDone = { [weak self, weak app, weak take] r in
            unregisterHotkey(.pickEnter); unregisterHotkey(.pickFull); unregisterHotkey(.pickLast)
            if !ScreenTextCopy.shared.picking { unregisterHotkey(.pickEsc) }     // shared with ⌥C's crosshair
            app?.picker = nil
            if app?.rec == nil { app?.busy = false }
            guard let r = r else { self?.restoreFocus(); return }
            self?.capture(r, picker: p, remember: true, take: take)
        }
        app.picker = p
        registerHotkey(.pickEnter, key: kVK_Return, mods: 0)
        registerHotkey(.pickEsc, key: kVK_Escape, mods: 0)
        registerHotkey(.pickFull, key: kVK_ANSI_F, mods: 0)
        let saved = (recordConfig()["last_snap_region"] as? [Double]).flatMap { r in
            r.count == 4 ? CGRect(x: r[0], y: r[1], width: r[2], height: r[3]) : nil
        } ?? lastRegionFromConfig()
        // a display unplugged since: no L (BlurtCore LastArea)
        opts.lastRegion = LastArea.usable(saved, screens: NSScreen.screens.map { toCG($0.frame) })
        // L = the last area, like F and ⏎ — only when there is one (the hint says it only then too)
        if opts.lastRegion != nil { registerHotkey(.pickLast, key: kVK_ANSI_L, mods: 0) }
        p.show(preselect: preselect)
    }

    /// Screen Recording as a snap sees it: allowed, or a test still stands in for the screen.
    static var screenAllowed: Bool {
        let env = ProcessInfo.processInfo.environment
        if env["BLURT_TEST_COMMANDS"] == "1", let still = env["BLURT_TEST_STILL"], still != "none" { return true }
        return SystemAccess.granted(.screen)
    }

    // MARK: batches

    /// Where a capture goes now: the current project, or the inbox (as a card) when the user picked none — or when
    /// the current project's folder can't be found (moved, renamed): nothing is written there (MissingFolder).
    /// With Recording & Items off there are no projects: always the inbox store, as a card.
    var target: Project { Capability.projectsShown ? ProjectRouting.shared.captureTarget : ProjectStore.shared.inbox }

    /// The store's open shots batch: the newest `-shots` session still collecting and under 12 h old, else a new one.
    /// Kept by the store's path, not the project's id: a project relocated with Locate… keeps its id but has a new
    /// store, and a batch kept from before still points into the old folder — writing there would make it again.
    func openBatch(for p: Project) -> ShotBatch {
        let key = StoreFolders.batchKey(p.store)
        open = open.filter { FileManager.default.fileExists(atPath: $0.value.dir.path) }    // cleaned up meanwhile
        if let b = open[key] {
            if StoreFolders.stillUsable(b.dir, store: p.store) { return b }
            open[key] = nil
        }
        let root = p.store.appendingPathComponent("sessions")
        StoreFolders.make(root)
        let recent = ((try? FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: [.creationDateKey])) ?? [])
            .filter { $0.lastPathComponent.hasSuffix("-shots") }.sorted { $0.lastPathComponent > $1.lastPathComponent }
        if let d = recent.first, let b = cardBatches.first(where: { canonicalPath($0.dir) == canonicalPath(d) }) ?? ShotBatch.load(d),
           (b.meta["state"] as? String ?? "collecting") == "collecting", b.meta["source"] == nil,
           Date().timeIntervalSince1970 - (b.shots.first?.wall ?? Date().timeIntervalSince1970) < 12 * 3600 {
            return adopt(b, key: key, project: p)
        }
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyyMMdd-HHmmss"
        let dir = root.appendingPathComponent(f.string(from: Date()) + "-shots")
        StoreFolders.make(dir.appendingPathComponent("shots"))
        let b = ShotBatch(dir: dir, inRecording: false)
        b.writeMeta(project: .some(p.isInbox ? nil : p.id))
        return adopt(b, key: key, project: p)
    }

    private func adopt(_ b: ShotBatch, key: String, project p: Project) -> ShotBatch {
        open[key] = b
        if !cardBatches.contains(where: { $0 === b }) { cardBatches.append(b) }      // any capture may become a card
        b.onChange = { hanging.refresh() }
        return b
    }

    // MARK: stills

    /// `region`: global top-left points. Also used directly by tests (`snapregion x,y,w,h`). With a note (v0.9-next):
    /// the picture freezes in place and the pen is on it (InkStage), the note bubble beside it; it flies up to become
    /// the card when the note is done (NoteBubble.close). `picker`: its dim stays until the stage is up.
    /// `take`: the recording it goes into (⌥A while recording) — its session, its video time.
    func capture(_ region: CGRect, withNote: Bool = true, picker: PickerController? = nil, remember: Bool = false, take: Recorder? = nil) {
        let ns = toNS(region)
        let t = take.map { $0.elapsed() }          // the moment of the snap on the video's clock
        // a busy Mac (2026-11-23: another app held the GPU) can keep ScreenCaptureKit from answering for seconds: after
        // `snapWait` the still the picker took as it opened stands in (the screen as the user saw it then), so the snap
        // isn't lost
        let standIn = { () -> (CGImage, CGFloat)? in
            guard let c = picker?.stills.cropped(ns) else { return nil }
            emit(["event": "snap_still_fallback"])
            return (c.image, c.scale)
        }
        captureStill(rect: region, showsCursor: false, within: Self.snapWait, standIn: standIn) { [weak self] img, scale in
            guard let self = self else { picker?.closeWindows(); return }
            guard let img = img else {
                picker?.closeWindows()
                self.snapFailed()
                self.restoreFocus()
                return
            }
            // "L last area" next time: only an area that gave a picture (BlurtCore LastArea)
            if remember { setRecordConfig("last_snap_region", [Int(region.minX), Int(region.minY), Int(region.width), Int(region.height)]) }
            self.playShutter()
            if let r = take, let rs = r.snaps, !r.stopping, let t = t {
                // into the take: its session, where the take goes (the note's chip says it; Change files its item elsewhere)
                let b = rs.batch
                let n = b.reserve()
                let shot = b.add(n: n, image: img, scale: scale, region: region, t: t, project: self.app?.takeProject?.id)
                shot.hangs = true
                self.takeBatch = b
                self.take = r
                b.onChange = { hanging.refresh() }
                rs.tookWithNote(shot, at: t)
                emit(["event": "snap", "n": n, "file": shot.file ?? "", "session": b.dir.path, "project": shot.project ?? NSNull(),
                      "in_place": withNote, "in_take": true, "t": (t * 1000).rounded() / 1000])
                island.refresh()
                return self.present(shot, img: img, ns: ns, withNote: withNote, picker: picker)
            }
            let p = self.target
            let b = self.openBatch(for: p)
            let n = b.reserve()
            let defaultProject: String? = (!p.isInbox && p.canEdit) ? p.id
                : ((Capability.projectsShown && TeamAuthStore.currentCredentials() != nil) ? "inbox" : nil)
            let shot = b.add(n: n, image: img, scale: scale, region: region, t: nil, project: defaultProject)
            emit(["event": "snap", "n": n, "file": shot.file ?? "", "session": b.dir.path, "project": shot.project ?? NSNull(),
                  "in_place": withNote])
            self.present(shot, img: img, ns: ns, withNote: withNote, picker: picker)
        }
    }

    /// How long ⌥A's capture of the area may take before the picker's own still stands in (without one it is waited
    /// for up to 10 s; the dim stays meanwhile).
    static let snapWait = 2.5

    /// A fresh snap on screen: frozen in place with the pen and its note (`withNote`), or straight onto its thread.
    private func present(_ shot: Shot, img: CGImage, ns: NSRect, withNote: Bool, picker: PickerController?) {
        if withNote {
            // (before anything else runs: the stage holds the shot back from the cards until it is done)
            InkStage.shared.open(shot, image: img, selection: ns)
            picker?.closeWindows()
            shutterFlash(ns, above: true)
            NoteBubble.shared.begin(shot, mode: .listen, inPlace: ns)
        } else {
            picker?.closeWindows()
            shutterFlash(ns)
            hanging.catchCapture(shot, from: ns)
            settled(shot)
            restoreFocus()
        }
    }

    /// The bubble's "Goes to X" chip: this capture goes to `project` instead (nil: it hangs as a card). The island's
    /// current project stays as it is.
    func retarget(_ s: Shot, to project: String?) {
        guard let b = s.batch, !s.deleted, Capability.projectsShown || project == nil else { return }
        let was = s.project
        if let p = project { b.assign(s, project: p, by: "capture") } else { b.release(s) }
        syncFinalizedVoiceProject(for: s)
        emit(["event": "retarget", "n": s.n, "from": was ?? NSNull(), "project": project ?? NSNull()])
    }

    /// No picture came back. Without Screen Recording access that is why: "Open Settings" starts the permission guide.
    /// With access, ScreenCaptureKit is asked once more: refused = a stale grant (an older build's: "re-allow Screen
    /// Recording", the guide's re-add form) — else a passing failure, "try again" (BlurtCore ScreenGrant).
    /// `use`: what the picture was for (⌥C / ⌥T say "copying text", not "snap").
    func snapFailed(use: ScreenHelp.Use = .snap) {
        let allowed = SystemAccess.granted(.screen)
        guard allowed else {
            emit(["event": "snap_failed", "screen_recording": false, "use": use.rawValue])
            return ScreenHelp.show(use, grant: .missing)
        }
        ScreenHelp.probe { ok in
            let grant = ScreenGrant.diagnose(preflight: true, probe: ok)
            emit(["event": "snap_failed", "screen_recording": true, "probe": ok, "grant": grant.rawValue, "use": use.rawValue])
            ScreenHelp.show(use, grant: grant)
        }
    }

    /// A picker's stills are in: none came back although macOS says Screen Recording is allowed. ScreenCaptureKit is
    /// asked: refused = a stale grant, said before an area is dragged for nothing — `close` shuts the picker at once
    /// (the dogfood's ⌥A / ⌥C / ⌥T opened as normal and only said "allow Screen Recording again" after the drag).
    static func checkStills(_ count: Int, use: ScreenHelp.Use, close: @escaping () -> Void) {
        guard count == 0, !NSScreen.screens.isEmpty, SystemAccess.granted(.screen) else { return }
        ScreenHelp.probe { ok in
            guard !ok else { return }
            close()
            emit(["event": "snap_failed", "screen_recording": true, "probe": ok, "grant": ScreenGrant.stale.rawValue,
                  "use": use.rawValue, "stage": "picker"])
            ScreenHelp.show(use, grant: .stale)
        }
    }

    func playShutter() {
        guard recordConfig()["snap_sound"] as? Bool ?? false else { return }     // off unless Settings → General turns it on
        let p = "/System/Library/Components/CoreAudio.component/Contents/SharedSupport/SystemSounds/system/Screen Capture.aif"
        if FileManager.default.fileExists(atPath: p) { NSSound(contentsOfFile: p, byReference: true)?.play() }
    }

    // MARK: voice notes

    /// A finished voice note (VoiceInput.swift): its wav is at shots/NNN.wav of `batch`. Uses the unified
    /// DictationStream pipeline (ASR + Dictation style/polish, no auto-translate).
    func voiceFinished(batch b: ShotBatch, n: Int, duration: Double, project: String?, stream: DictationStream? = nil,
                       style: DictationStyle = .light, heard: String? = nil, structured: Bool = false,
                       onFinished: ((String?) -> Void)? = nil) {
        let s = b.addVoice(n: n, duration: duration, project: project)
        s.heard = heard         // the card shows the words already heard until its own are in
        if structured {
            // Structured (⇧ while it listened): overrides Dictation style to Structured (kept in shots.jsonl for retry)
            s.structure = true
            b.save(s)
        }
        if let st = stream { streamed[ObjectIdentifier(s)] = (st, style, onFinished) }
        emit(["event": "voice", "n": n, "session": b.dir.path, "duration": duration, "project": project ?? NSNull(),
              "streamed": stream != nil])
        if project == nil {
            hanging.catchCapture(s, from: island.frameOnScreen)
            transcribe(s) { _ in }
        } else {
            transcribe(s) { [weak self] _ in self?.settled(s) }
        }
    }

    /// Resolves the final server project ID for `s` at transcription/commit time (nil = Unassigned / Copy Only).
    static func serverProjectID(for s: Shot) -> String? {
        guard let pid = s.project, !pid.isEmpty, pid != "inbox" else { return nil }
        return ProjectStore.serverProjectID(ProjectStore.shared.project(id: pid))
    }

    /// Unified Dictation ASR + polish for every voice capture (screenshot voice notes & ⌥V voice notes).
    /// One run per capture at a time: a second caller waits for the first.
    private func transcribe(_ s: Shot, then: @escaping (String?) -> Void) {
        guard s.voice != nil, s.said == nil, let wav = s.voiceURL else { return then(s.said) }
        guard FileManager.default.fileExists(atPath: wav.path) else {
            // the wav is gone (trashed by hand, a half-written note): nothing to transcribe, nothing to show
            if s.kind == .shot { dropVoice(s, reason: "missing") } else { s.transcription = .failed; hanging.update(s) }
            return then(nil)
        }
        let key = ObjectIdentifier(s)
        if pendingWords[key] != nil { pendingWords[key]?.append(then); return }
        pendingWords[key] = [then]
        let take = wordsTake[key] ?? 0
        s.transcription = .pending
        hanging.update(s)
        if let attached = streamed.removeValue(forKey: key), Snapper.testWords == nil {
            let st = attached.stream
            let effectiveStyle: DictationStyle = s.structure ? .structured : attached.style
            let initialProjectID = Self.serverProjectID(for: s)
            st.setProjectID(initialProjectID)
            let t0 = CACurrentMediaTime()
            let workToken = NoteWorkToken()
            inFlightWork[key]?.end()
            inFlightWork[key] = workToken
            runningStreams[key] = st
            st.finish(keyUp: t0, structure: effectiveStyle.structures, onlyForLists: effectiveStyle == .auto, translate: nil) { [weak self] r in
                workToken.end()
                if let self = self {
                    if self.inFlightWork[key] === workToken { self.inFlightWork.removeValue(forKey: key) }
                    if self.runningStreams[key] === st { self.runningStreams.removeValue(forKey: key) }
                }
                let pick = effectiveStyle.pick(light: r.text, structured: r.structured)
                let picked = pick.text.trimmingCharacters(in: .whitespacesAndNewlines)
                let usedStructured = (effectiveStyle == .structured || pick.list) && r.structureModel != nil && r.structured != nil
                let polishModel = usedStructured ? r.structureModel : r.model
                let fellBack = usedStructured ? false : r.fellBack
                let reason = usedStructured ? nil : r.reason
                let failed = r.asrError != nil
                let text: String? = failed ? nil : picked
                if let self = self, take == self.wordsTake[key] ?? 0 {
                    if !failed, s.structure {
                        s.saidRaw = VoiceNoteStructure.keep(raw: r.raw, structured: r.structured).raw
                    }
                    let currentProjectID = Self.serverProjectID(for: s)
                    if !failed, !picked.isEmpty {
                        let dur = s.duration ?? DictationStream.seconds(of: wav)
                        self.recordAndFinalizeVoice(for: s, takeID: st.id, raw: r.asrText.isEmpty ? r.raw : r.asrText,
                                                    polished: picked, duration: dur,
                                                    appName: st.opt.appName, appBundle: st.opt.appBundle,
                                                    projectID: currentProjectID, asrModel: r.asrModel,
                                                    polishModel: polishModel, wavURL: wav, chunked: r.chunked)
                        if currentProjectID != initialProjectID {
                            Dictation.moveVoiceMemoAsset(takeID: st.id, projectID: currentProjectID)
                        }
                        if s.deleted {
                            self.scheduleDiscardedVoiceCleanup(for: s)
                        }
                    }
                }
                attached.onFinished?(text)
                emit(["event": "voice_stream_done", "n": s.n, "ok": !failed, "chars": picked.count,
                      "ms": Int((CACurrentMediaTime() - t0) * 1000), "asr_ms": r.timing["asr_ms"] ?? -1,
                      "polish_ms": r.timing["polish_ms"] ?? -1, "structure_ms": r.timing["structure_ms"] ?? -1,
                      "polished": polishModel != nil,
                      "fell_back": fellBack, "reason": reason ?? NSNull()])
                guard let self = self else { return }
                self.wordsArrived(s, text, key: key, take: take, via: "stream", why: r.asrError?.code)
            }
            return
        }
        transcribeWhole(s, wav, key: key, take: take)
    }

    static func voiceTakeID(for s: Shot, take: Int = 0) -> String {
        let base = "v-\(s.batch?.dir.lastPathComponent ?? "card")-\(ShotBatch.name(s.n))"
        return take > 0 ? "\(base)-r\(take)" : base
    }

    /// Whole-WAV transcription + polish through Dictation's unified pipeline (retries, Edit Note re-records, tests).
    private func transcribeWhole(_ s: Shot, _ wav: URL, key: ObjectIdentifier, take: Int) {
        let fail = Snapper.testFailWords()
        let takeID = Self.voiceTakeID(for: s, take: take)
        let initialProjectID = Self.serverProjectID(for: s)
        let forceStructured = s.structure
        let front = prevApp
        let dur = s.duration
        DispatchQueue.global(qos: .userInitiated).async {
            let workToken = NoteWorkToken()
            defer { workToken.end() }
            if let d = Snapper.testWordsDelay { Thread.sleep(forTimeInterval: d) }
            if fail {
                DispatchQueue.main.async { self.wordsArrived(s, nil, key: key, take: take, via: "whole", why: nil) }
                return
            }
            if let tw = Snapper.testWords {
                let text = tw.trimmingCharacters(in: .whitespacesAndNewlines)
                DispatchQueue.main.async { self.wordsArrived(s, text, key: key, take: take, via: "whole", why: nil) }
                return
            }
            let res = Dictation.shared.transcribeAndPolishVoiceMemo(wav: wav, takeID: takeID, front: front,
                                                                    projectID: initialProjectID, forceStructured: forceStructured)
            let failed = res.asrError != nil
            let text: String? = failed ? nil : res.text.trimmingCharacters(in: .whitespacesAndNewlines)
            DispatchQueue.main.async {
                if take == self.wordsTake[key] ?? 0 {
                    let currentProjectID = Self.serverProjectID(for: s)
                    if !failed, let t = text, !t.isEmpty {
                        let seconds = dur ?? DictationStream.seconds(of: wav)
                        let bundle = front?.bundleIdentifier
                        let appName = AppNames.name(for: bundle, running: front)
                        self.recordAndFinalizeVoice(for: s, takeID: takeID, raw: res.raw, polished: t, duration: seconds,
                                                    appName: appName, appBundle: bundle, projectID: currentProjectID,
                                                    asrModel: res.asrModel, polishModel: res.polishModel,
                                                    wavURL: wav, chunked: res.chunked)
                        if currentProjectID != initialProjectID {
                            Dictation.moveVoiceMemoAsset(takeID: takeID, projectID: currentProjectID)
                        }
                        if s.deleted {
                            self.scheduleDiscardedVoiceCleanup(for: s)
                        }
                    }
                    if let sr = res.structuredRaw { s.saidRaw = sr }
                }
                self.wordsArrived(s, text, key: key, take: take, via: "whole", why: res.asrError?.code)
            }
        }
    }

    /// The words of `s` are in (nil: transcription failed; "": no speech in it). `take`: which recording they are of
    /// (the words of a take since replaced by a re-record are dropped: voiceReplaced).
    private func wordsArrived(_ s: Shot, _ text: String?, key: ObjectIdentifier, take: Int, via: String,
                              why: String? = nil) {
        guard take == wordsTake[key] ?? 0 else {
            return emit(["event": "voice_text_stale", "n": s.n, "via": via])
        }
        emit(["event": "voice_text", "n": s.n, "ok": text != nil, "empty": text?.isEmpty ?? false, "via": via,
              "wall": Date().timeIntervalSince1970])
        let quiet = quietWords.remove(key) != nil
        if !s.deleted {
            if let t = text, !t.isEmpty {
                s.said = t
                s.transcription = .idle
                s.batch?.save(s)
            } else if text != nil {
                s.transcription = .idle
                if s.kind == .shot { dropVoice(s, reason: "no_speech") } else {
                    // a voice note the speech model found no words in: kept as audio, "No words recognized · Retry"
                    s.said = ""
                    s.batch?.save(s)
                    if !quiet { wordsToast(s, "capture.voice.no_words") }
                }
            } else {
                s.transcription = .failed
                // the cards may be tucked away: the island says it, with Retry (the card's menu has it too)
                if !quiet { failedToast(s, why) }
            }
            hanging.update(s)
        } else if s.transcription == .pending {
            s.transcription = .idle
        }
        for f in pendingWords.removeValue(forKey: key) ?? [] { f(s.said) }
    }

    /// "Couldn't turn the note into words · Retry" / "No words recognized · Retry".
    private func wordsToast(_ s: Shot, _ key: String, table: String = "Capture") {
        var t = Island.Toast(text: Loc.t(key, table: table), actionTitle: Loc.t("capture.retry", table: "Capture")) { [weak self] in
            self?.retryWords(s)
        }
        t.seconds = 8
        // one per capture (Island's ToastQueue): two notes that failed each keep their Retry — keyless toasts with the
        // same text would take each other's place
        t.key = Snapper.wordsToastKey(s)
        island.toast(t)
    }
    /// Recognition errors use the same team account and retry actions as dictation.
    private func failedToast(_ s: Shot, _ why: String?) {
        let line = DictationASRFailure(code: why).line
        if let key = line.teamAccountNotice {
            let recovery: CaptureAccountAction = line == .cloudKey ? .signIn : .account
            island.toast(Loc.t(key, table: "Dictation"), key: Snapper.wordsToastKey(s), icon: .warning, seconds: 8,
                         actionTitle: T(recovery.titleKey), action: recovery.open)
        } else if line == .cloudOffline {
            wordsToast(s, line.key, table: "Dictation")
        } else {
            wordsToast(s, "capture.voice.words_failed")
        }
    }
    static func wordsToastKey(_ s: Shot) -> String { "capture.words.\(ObjectIdentifier(s).hashValue)" }
    /// transcriptions started at launch (restore): no toast each — the cards show it
    private var quietWords = Set<ObjectIdentifier>()
    private var pendingWords: [ObjectIdentifier: [(String?) -> Void]] = [:]
    /// how many times a capture's recording was replaced (Edit Note's re-record): words of an older take are stale
    private var wordsTake: [ObjectIdentifier: Int] = [:]

    /// The note bubble's live stream for `s` (unified DictationStream): the card's polished words come from it.
    func attach(_ st: DictationStream, style: DictationStyle, to s: Shot) {
        streamed[ObjectIdentifier(s)] = (st, style, nil)
    }

    /// `s`'s words (they may already be coming), then `then` with them (nil: none / failed).
    func fetchWords(_ s: Shot, then: @escaping (String?) -> Void) { transcribe(s, then: then) }

    /// The bubble dropped `s`'s voice (abandoned for typing): words still coming for it are not its words.
    func forgetWords(_ s: Shot) {
        let key = ObjectIdentifier(s)
        wordsTake[key, default: 0] += 1
        inFlightWork.removeValue(forKey: key)?.end()
        streamed.removeValue(forKey: key)?.stream.cancel()
        runningStreams.removeValue(forKey: key)?.cancel()
        if let fv = s.finalizedVoice {
            s.finalizedVoice = nil
            Dictation.deleteVoiceMemoAsset(takeID: fv.takeID)
        }
        s.transcription = .idle
        for f in pendingWords.removeValue(forKey: key) ?? [] { f(nil) }
    }

    /// An edit kept a re-record over `s`'s voice (its `said` is nil again). Words still coming for the old take are
    /// dropped when they land, and whoever waited for them gets the new take's words instead.
    func voiceReplaced(_ s: Shot) {
        let key = ObjectIdentifier(s)
        wordsTake[key, default: 0] += 1
        inFlightWork.removeValue(forKey: key)?.end()
        streamed.removeValue(forKey: key)?.stream.cancel()
        runningStreams.removeValue(forKey: key)?.cancel()
        if let fv = s.finalizedVoice {
            s.finalizedVoice = nil
            Dictation.deleteVoiceMemoAsset(takeID: fv.takeID)
        }
        s.transcription = .idle
        guard let waiting = pendingWords.removeValue(forKey: key) else { return }
        emit(["event": "voice_replaced", "n": s.n, "waiting": waiting.count])
        transcribe(s) { t in waiting.forEach { $0(t) } }
    }
    /// One-shot balanced token for `VoiceInput.beginNoteWork()` / `endNoteWork()` so cancelling a stream never leaks.
    private final class NoteWorkToken {
        private let lock = NSLock()
        private var ended = false
        init() { VoiceInput.beginNoteWork() }
        func end() {
            lock.lock()
            let shouldEnd = !ended
            ended = true
            lock.unlock()
            if shouldEnd { VoiceInput.endNoteWork() }
        }
        deinit { end() }
    }
    private var inFlightWork: [ObjectIdentifier: NoteWorkToken] = [:]
    private var runningStreams: [ObjectIdentifier: DictationStream] = [:]
    /// voice notes / screenshot notes running through the unified DictationStream until their words are in
    private var streamed: [ObjectIdentifier: (stream: DictationStream, style: DictationStyle, onFinished: ((String?) -> Void)?)] = [:]

    private func recordAndFinalizeVoice(for s: Shot, takeID: String, raw: String, polished: String, duration: Double,
                                        appName: String?, appBundle: String?, projectID: String?,
                                        asrModel: String?, polishModel: String?, wavURL: URL?, chunked: Bool) {
        s.finalizedVoice = (takeID: takeID, projectID: projectID)
        Dictation.finalizeVoiceMemoAsset(takeID: takeID, raw: raw, polished: polished, duration: duration,
                                         appName: appName, appBundle: appBundle, projectID: projectID,
                                         asrModel: asrModel, polishModel: polishModel, wavURL: wavURL, chunked: chunked)
    }

    func syncFinalizedVoiceProject(for s: Shot, forceProjectID: String?? = nil) {
        guard var fv = s.finalizedVoice else { return }
        let target: String? = forceProjectID ?? Self.serverProjectID(for: s)
        guard fv.projectID != target else { return }
        fv.projectID = target
        s.finalizedVoice = fv
        Dictation.moveVoiceMemoAsset(takeID: fv.takeID, projectID: target)
    }

    /// After `VoiceInput.undoSeconds`, delete a discarded shot's archived `voice_assets` row if it was not undone.
    private func scheduleDiscardedVoiceCleanup(for s: Shot) {
        let del = s.deletions
        DispatchQueue.main.asyncAfter(deadline: .now() + VoiceInput.undoSeconds + 0.5) {
            guard s.deleted, s.deletions == del, let fv = s.finalizedVoice else { return }
            s.finalizedVoice = nil
            Dictation.deleteVoiceMemoAsset(takeID: fv.takeID)
        }
    }
    /// Scripted checks (test commands only): BLURT_TEST_WORDS_DELAY=SECS holds every transcription back that long, so
    /// a voice card can be dragged before its words are there.
    static let testWordsDelay: Double? = {
        let env = ProcessInfo.processInfo.environment
        return env["BLURT_TEST_COMMANDS"] == "1" ? env["BLURT_TEST_WORDS_DELAY"].flatMap(Double.init) : nil
    }()
    /// Scripted checks (test commands only): BLURT_TEST_WORDS_FAIL=N — the first N transcriptions fail.
    private static var testFailsLeft: Int = {
        let env = ProcessInfo.processInfo.environment
        return env["BLURT_TEST_COMMANDS"] == "1" ? env["BLURT_TEST_WORDS_FAIL"].flatMap(Int.init) ?? 0 : 0
    }()
    /// Scripted checks (test commands only): BLURT_TEST_WORDS=TEXT stands in for the speech model's answer (the whole
    /// wav's).
    static let testWords: String? = {
        let env = ProcessInfo.processInfo.environment
        return env["BLURT_TEST_COMMANDS"] == "1" ? env["BLURT_TEST_WORDS"] : nil
    }()
    private static func testFailWords() -> Bool {
        guard testFailsLeft > 0 else { return false }
        testFailsLeft -= 1
        return true
    }

    /// A shot's spoken note that holds no words: the wav goes, and with it the mic mark — the shot keeps its typed note.
    private func dropVoice(_ s: Shot, reason: String) {
        if let u = s.voiceURL { try? FileManager.default.removeItem(at: u) }
        s.voice = nil
        s.said = nil
        s.transcription = .idle
        s.batch?.save(s)
        emit(["event": "voice_dropped", "n": s.n, "reason": reason])
    }

    /// "Retry Transcription" (a card's menu, after "Couldn't transcribe").
    func retryWords(_ s: Shot) {
        guard s.voice != nil, CardNote.clean(s.said) == nil, !s.deleted else { return }
        if s.said != nil { s.said = nil }             // "No words recognized": ask again
        if s.transcription == .failed { s.transcription = .idle }
        island.dropToasts(key: Snapper.wordsToastKey(s))       // its Retry is being done
        emit(["event": "voice_retry", "n": s.n, "intended_project": s.intendedProject ?? NSNull()])
        transcribe(s) { [weak self] _ in self?.settled(s) }
    }

    /// The words of every spoken note among `shots` that has none yet (a card dragged onto a project while its words
    /// were still coming), then `then` — so the item gets them as its title and quote, not "Screenshot 14:32".
    private func words(for shots: [Shot], then: @escaping () -> Void) {
        let need = shots.filter(\.needsWords)
        guard !need.isEmpty else { return then() }
        var left = need.count
        for s in need {
            transcribe(s) { _ in left -= 1; if left == 0 { then() } }
        }
    }

    // MARK: where a capture goes once it is complete

    /// The note bubble closed (or there was none), or a capture's words came in: where it goes now (BlurtCore
    /// CaptureRoute). With a project it is filed without an agent — with its note, or without one; a spoken note is
    /// transcribed first (also next to typed text: the item gets both). Its words couldn't be had and nothing was
    /// typed → a card that remembers the project (Retry files it there). Auto: a card, its words fetched for it.
    func settled(_ s: Shot) {
        guard !s.deleted, let b = s.batch else { return }
        // a snap of a take goes with the recording (its organizing run makes the item): only its words are fetched
        if b.inRecording {
            if s.needsWords { transcribe(s) { _ in } }
            return
        }
        // Recording & Items off: nothing is filed — a card, its words fetched for it. (One left on its way into a
        // project by an earlier quit waits as it is: `restore` picks it up again once the switch is back on.)
        guard Capability.projectsShown else {
            if s.needsWords { transcribe(s) { _ in } }
            return
        }
        let filing = s.assignedBy == "capture" ? s.project : nil
        // no words: the transcription failed, or a voice note held none (a shot's empty voice was dropped already)
        let noWords = s.transcription == .failed || (s.kind == .voice && s.voice != nil && s.said?.isEmpty == true)
        let route = CaptureRoute.decide(project: filing, intended: s.intendedProject, isCard: s.isCard, needsWords: s.needsWords,
                                        noWords: noWords, hasNote: s.words != nil)
        switch route {
        case .transcribeFirst:
            // a card's words in auto mode: for the card, a copy and the item it becomes; otherwise routed again after
            if filing == nil && s.intendedProject == nil { transcribe(s) { _ in } }
            else { transcribe(s) { [weak self] _ in self?.settled(s) } }
        case .file(let p):
            if filing == nil { b.assign(s, project: p, by: "capture") }      // a card filed where it was taken for
            file([s], in: b, project: p)
        case .cardKeepingProject(let p):
            hangAsCard(s, keeping: p)
        case .card, .none:
            // (taken while the current project's folder is gone: a card — `target` — and `capture` said why)
            break
        }
    }

    /// Taken with a project, but its words couldn't be had: a card until Retry gets them, then it is filed there.
    private func hangAsCard(_ s: Shot, keeping p: String) {
        guard let b = s.batch else { return }
        b.release(s, keeping: p)
        emit(["event": "card", "n": s.n, "session": b.dir.path, "reason": "no_words", "intended_project": p])
        if hanging.screenRect(of: s) == nil { hanging.catchCapture(s, from: island.frameOnScreen) }
        hanging.refresh()
    }

    /// Captures → items with captures.py: the note is the item, no agent, no tokens. A process job (K4) all the
    /// same, so the island sorts it and the main window lists it (usage: 0 tokens).
    func file(_ shots: [Shot], in b: ShotBatch, project: String) {
        let ns = shots.map(\.n)
        for s in shots { hanging.pullIn(s) }
        island.expectProcess(session: b.dir, captures: ns)
        filing += 1
        words(for: shots) { b.sync { self.write(shots, in: b, project: project) } }
    }
    /// filings under way (prepareForQuit waits for them a moment)
    private var filing = 0

    private func write(_ shots: [Shot], in b: ShotBatch, project: String) {
        let ns = shots.map(\.n)
        do {
            let job = JobWriter(type: .process, project: project, session: b.dir, title: T("job.title.filed"))
            job.setCaptures(ns)
            job.step("prepare", .done)
            job.step("write", .running)
            emit(["event": "file", "session": b.dir.path, "captures": ns, "project": project, "job": job.id])
            Task {
                var r: [String: Any]?
                var why: String?
                var code = "io"
                do {
                    r = try await ScriptRunner.shared.json("captures.py", ["file", b.dir.path, "--captures"] + ns.map(String.init)
                                                            + ["--project", project], timeout: 120)
                } catch ScriptError.failed(_, let out, let err) {
                    code = Scripts.json(out)?["code"] as? String ?? "io"
                    why = Scripts.json(out)?["error"] as? String ?? err
                } catch { why = "\(error)" }
                let (r0, why0, code0) = (r, why, code)
                await MainActor.run {
                    let (r, why, code) = (r0, why0, code0)
                    let made = r?["items"] as? [[String: Any]] ?? []
                    job.setItems(made.compactMap { $0["uid"] as? String })
                    job.setUsage(tokens: 0, agent: nil, model: nil, effort: nil)
                    job.step("write", r == nil ? .failed : .done)
                    for st in ["transcribe", "frames"] { job.step(st, .skipped) }
                    job.finish(r == nil ? .failed : .done, error: why.map { JobError(code: code, message: $0, hintKey: nil) })
                    self.filing = max(0, self.filing - 1)
                    emit(["event": "filed", "job": job.id, "items": made.compactMap { $0["id"] as? String }, "tokens": 0])
                    guard let first = made.first else { return }
                    let madeUIDs = made.compactMap { $0["uid"] as? String }
                    if !madeUIDs.isEmpty {
                        TeamSyncStore.shared.enqueueSync(uids: madeUIDs)
                    }
                    self.announceFiled(project: project, id: first["id"] as? String, uids: madeUIDs)
                }
            }
        }
    }

    /// One quiet line in the island: "Filed to ordo-platform · OP-14 · Change" (the project's key badge in its
    /// colour); Change picks another project for what was just filed (Refile).
    private func announceFiled(project: String, id: String?, uids: [String]) {
        let store = ProjectStore.shared
        let p = project == "inbox" ? store.inbox : store.project(id: project)
        let full = p?.name ?? project
        let ids = (id ?? "") + (uids.count > 1 ? " +\(uids.count - 1)" : "")
        // a long name loses its middle so the line stays one line at the open island's width, as the sidebar shows it
        // ("口喷鸡 i…试截断）"): wrapped, it left "断）" alone on a line and the ID on a third
        let font = NSFont.systemFont(ofSize: 13, weight: .medium), small = NSFont.systemFont(ofSize: 12, weight: .medium)
        let change = Loc.t("capture.change", table: "Capture")
        let room = Island.openW - IslandLayout.textColumn - IslandLayout.toastInset - 16
            - ceil((change as NSString).size(withAttributes: [.font: small]).width) - 28
        let name = MiddleTruncate.fit(full, in: { Loc.t("capture.filed", table: "Capture", $0, ids) },
                                      fits: { ceil(($0 as NSString).size(withAttributes: [.font: font]).width) <= room })
        var t = Island.Toast(text: Loc.t("capture.filed", table: "Capture", name, ids), actionTitle: change) {
            Refile.items(uids, from: project)
        }
        t.badge = p.map { ($0.key, ProjectLook.color($0)) }
        island.expectFiled(max(uids.count, id == nil ? 0 : 1))
        island.toast(t)
    }

    /// A card dropped on a project (or "inbox" = Unassigned) in the island: filed there, like a capture with a note.
    func assign(_ s: Shot, to project: String) { assign([s], to: project) }

    /// Cards — one, or a ⌘-click selection — onto a project (Move To ▸, a drop on the island): each batch's filed in
    /// one go, the user's own choice (assigned_by "user").
    func assign(_ shots: [Shot], to project: String) {
        guard Capability.projectsShown else { return }
        var by: [ObjectIdentifier: (ShotBatch, [Shot])] = [:]
        var order: [ObjectIdentifier] = []
        for s in shots where s.isCard {
            guard let b = s.batch else { continue }
            b.assign(s, project: project, by: "user")
            let k = ObjectIdentifier(b)
            if by[k] == nil { order.append(k) }
            by[k, default: (b, [])].1.append(s)
        }
        for k in order {
            guard let (b, ss) = by[k] else { continue }
            emit(["event": "assign", "n": ss.map(\.n), "session": b.dir.path, "project": project])
            file(ss, in: b, project: project)
        }
    }

    /// The cards, to an agent — one run per batch, with the cards' processing model. `project` set ("Organize" with
    /// a current project): they all go there; nil: into Unassigned, the run told the projects so it can suggest one
    /// per item (nothing moves — "Looks like X · Move" in the main window). `shots`: just these (a card's own
    /// "Organize", a drop on Organize); nil: every hanging card (the island's Organize, "Organize All Cards").
    func handToAI(project: String? = nil, shots: [Shot]? = nil) {
        guard Capability.projectsShown else { return }          // Organize makes items: Recording & Items'
        let all = (shots ?? cards).filter(\.isCard)
        guard !all.isEmpty else { return }
        NoteBubble.shared.commit()
        if TeamAuthStore.requiresTeam {
            guard TeamAuthStore.currentCredentials() != nil else {
                return island.toast(T("team.login.sign_in_required"), key: "organize", icon: .warning,
                                    actionTitle: T("team.menu.sign_in"), action: CaptureAccountAction.signIn.open)
            }
            return organizeInCloud(all, project: project)
        }
        // the cards come off the notch only once an agent can take them: none usable → they stay, and the island says why
        agentReady { [weak self] ok in
            guard let self = self else { return }
            guard ok else {
                emit(["event": "organize_no_agent", "captures": all.map(\.n)])
                // no agent CLI to run in the background: an agent app with the skill (WorkBuddy, Cursor…) organizes
                // when asked in its chat — copy what to say there; none known to have it → Settings → Agents
                var t: Island.Toast
                if let chat = MainActor.assumeIsolated({ AgentsModel.shared.chatAgentName }) {
                    t = Island.Toast(text: Loc.t("capture.sort.no_agent.chat", table: "Capture", chat),
                                     actionTitle: Loc.t("capture.sort.copy_request", table: "Capture")) {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(Loc.t("capture.sort.request", table: "Capture"), forType: .string)
                        emit(["event": "organize_request_copied", "agent": chat])
                        var done = Island.Toast(text: Loc.t("capture.sort.request_copied", table: "Capture", chat), actionTitle: nil, action: nil)
                        done.icon = .check
                        island.toast(done)
                    }
                } else {
                    t = Island.Toast(text: Loc.t("capture.sort.no_agent", table: "Capture"),
                                     actionTitle: Loc.t("capture.sort.set_up", table: "Capture")) {
                        AppEnvironment.settings?.show(pane: SettingsPane.agents.rawValue)
                    }
                }
                t.icon = .warning           // a failure leads with the attention triangle (system.md §3.2)
                t.seconds = 8
                return island.toast(t)
            }
            self.giveToAI(all.filter(\.isCard), project: project)
        }
    }

    /// Is any coding agent usable now (AgentHub's cached check)? Tests: BLURT_TEST_AGENTS=none|ready; a stubbed
    /// process (BLURT_TEST_PROCESS) counts as ready.
    private func agentReady(_ then: @escaping (Bool) -> Void) {
        let env = ProcessInfo.processInfo.environment
        if env["BLURT_TEST_COMMANDS"] == "1", let t = env["BLURT_TEST_AGENTS"] { return then(t != "none") }
        if env["BLURT_TEST_PROCESS"] != nil { return then(true) }
        let hub = AgentHub.shared
        hub.check(hub.order()) { st in then(st.contains { $0.state.usable }) }
    }

    /// Team Cloud organize: uploads card media to OSS, submits server-side organize job, and pulls created items.
    private func organizeInCloud(_ all: [Shot], project: String?) {
        guard !all.isEmpty else { return }
        for s in all {
            s.batch?.assign(s, project: project ?? "inbox", by: project == nil ? "ai" : "user")
        }
        hanging.pullInAll(all)
        var running = Island.Toast(text: T("team.organize.running"), actionTitle: nil, action: nil)
        running.key = "cloud-organize"
        running.seconds = 180
        island.toast(running)
        words(for: all) {
            Task { @MainActor in
                do {
                    let createdIDs = try await TeamSyncStore.shared.organizeCards(shots: all, projectID: project)
                    var done = Island.Toast(
                        text: createdIDs.isEmpty ? T("notify.done.none") : TP("main.organize.created", createdIDs.count),
                        actionTitle: createdIDs.first != nil ? T("action.view") : nil,
                        action: createdIDs.first.map { uid in { MainWindowController.shared.reveal(uid: uid) } }
                    )
                    done.key = "cloud-organize"
                    done.icon = createdIDs.isEmpty ? nil : .check
                    done.seconds = 6
                    island.toast(done)
                } catch {
                    for s in all where !s.deleted {
                        s.batch?.release(s)
                        if hanging.screenRect(of: s) == nil { hanging.catchCapture(s, from: island.frameOnScreen) }
                    }
                    hanging.refresh()
                    var fail = Island.Toast(text: T("team.organize.failed"), actionTitle: nil, action: nil)
                    fail.key = "cloud-organize"
                    fail.icon = .warning
                    fail.seconds = 8
                    island.toast(fail)
                }
            }
        }
    }

    private func giveToAI(_ all: [Shot], project: String?) {
        guard !all.isEmpty else { return }
        var by: [ObjectIdentifier: (ShotBatch, [Int])] = [:]
        for s in all {
            guard let b = s.batch else { continue }
            b.assign(s, project: project, by: project == nil ? "ai" : "user")
            by[ObjectIdentifier(b), default: (b, [])].1.append(s.n)
        }
        hanging.pullInAll(all)
        for (b, ns) in by.values {
            emit(["event": "organize", "session": b.dir.path, "captures": ns, "project": project ?? NSNull()])
            island.expectProcess(session: b.dir, captures: ns)
            process(b, ns, project: project)
        }
    }

    /// Delete (a card's ×, its menu, ⌫ on a card with the keyboard on it): no question first — it falls off its thread
    /// and the island says "Deleted · Undo" for a few seconds. Its files stay where they are a little longer than that
    /// (CardDelete.recycleAfter), then go to the Trash; Undo puts the card back on its thread. Deletes while that Undo
    /// is offered join it (BlurtCore CardUndo): "Deleted N cards · Undo" brings back every one of them.
    func delete(_ s: Shot) { delete([s]) }

    /// "Delete All N Cards" (the island's menu): every hanging card, one Undo for all of them.
    func deleteAllCards() {
        NoteBubble.shared.cancel()
        delete(cards)
    }

    private static let deleteToast = "cards.delete"
    /// What the delete Undo showing now would bring back, and where each one's files went in the Trash.
    private var undoable = CardUndo<Shot>()
    private var trashedFiles: [ObjectIdentifier: [URL: URL]] = [:]

    /// Deletes `shots` (the Cards page's selection, Delete All): one "Deleted · Undo" for all of them. `undo`: the
    /// window it was done in (the Cards page's): ⌘Z there brings them back too, and doesn't drop the cards under the
    /// notch over the window; several at once keep their Undo 8 s (97 cards' went before it could be reached).
    func delete(_ shots: [Shot], undo: UndoManager? = nil) {
        for s in shots where NoteBubble.shared.shot === s { NoteBubble.shared.cancel() }
        // (a fresh shot's bubble discards it itself, with its own Undo)
        let gone = shots.filter { !$0.deleted && $0.batch != nil }
        guard !gone.isEmpty else { return }
        let live = island.toastLive(key: Snapper.deleteToast)
        // (the Trash locations stay known while an Undo — the island's or a window's ⌘Z — may still ask for them)
        if !live && undo == nil && !pageUndoPending { trashedFiles = [:] }
        let all = undoable.add(gone, live: live)
        for s in gone {
            hanging.drop(s)
            s.batch?.delete(s, recycleAfter: CardDelete.recycleAfter) { [weak self] moved in self?.trashedFiles[ObjectIdentifier(s)] = moved }
        }
        emit(["event": "delete", "captures": gone.map(\.n), "undo": all.map(\.n),
              "sessions": Array(Set(gone.compactMap { $0.batch?.dir.path }))])
        let text = all.count == 1 ? Loc.t("capture.card.deleted", table: "Capture")
                                  : Loc.plural("capture.card.deleted_n", table: "Capture", count: all.count)
        let fromPage = undo != nil
        var t = Island.Toast(text: text, actionTitle: Loc.t("capture.undo", table: "Capture")) { [weak self] in self?.undelete(fromPage: fromPage) }
        t.seconds = all.count > 1 ? max(CardDelete.undoSeconds, 8) : CardDelete.undoSeconds
        if let u = undo {
            pageUndoPending = true
            u.registerUndo(withTarget: self) { me in me.undelete(gone, fromPage: true) }
            u.setActionName(Loc.t("capture.card.delete", table: "Capture"))
        }
        t.overOpen = true               // the island may be open over the cards: the Undo shows at once all the same
        t.key = Snapper.deleteToast     // a delete while it shows joins it, and the toast says so
        island.toast(t)
    }

    /// A window's ⌘Z may still bring deleted cards back (their Trash locations are kept for it).
    private var pageUndoPending = false

    /// Undo of a delete: back on their threads, where they hung (the cards keep the order they were taken in).
    /// `these`: a window's ⌘Z, the cards that delete took; else the island's Undo, everything it covers. `fromPage`:
    /// asked for on the Cards page — the cards don't come down under the notch over the window.
    private func undelete(_ these: [Shot]? = nil, fromPage: Bool = false) {
        let back: [Shot]
        if let t = these {
            back = t.filter(\.deleted)
            _ = undoable.take()
            island.dropToasts(key: Snapper.deleteToast)
        } else {
            back = undoable.take().filter(\.deleted)
        }
        for s in back { s.batch?.undelete(s, from: trashedFiles.removeValue(forKey: ObjectIdentifier(s)) ?? [:]) }
        emit(["event": "undo_delete", "captures": back.map(\.n)])
        hanging.refresh()
        // a card used in another app comes back to the Cards panel's History, not to a thread
        if back.contains(where: { $0.taken != nil }) { takenChanged() }
        if !fromPage, back.contains(where: { $0.taken == nil }) { hanging.show(peek: 2.5) }
    }

    /// Esc in the note bubble: this capture goes to the Trash; "Discarded · Undo" for 5 s (as long as a discarded voice
    /// note's) brings it back (with what was typed, said and drawn), and it then goes where it would have gone.
    func discard(_ s: Shot) {
        guard let b = s.batch else { return }
        hanging.drop(s)
        emit(["event": "discard", "n": s.n, "session": b.dir.path])
        b.delete(s) { [weak self] trashed in
            var t = Island.Toast(text: Loc.t("capture.discarded", table: "Capture"), actionTitle: Loc.t("capture.undo", table: "Capture")) {
                self?.undoDiscard(s, trashed: trashed)
            }
            t.seconds = VoiceInput.undoSeconds
            island.toast(t)
            self?.scheduleDiscardedVoiceCleanup(for: s)
        }
    }

    // MARK: taken — dragged out and dropped in another app (v0.8.1)

    /// A card dragged out and dropped in another app: it has done its job, so it leaves its thread — but it is "taken",
    /// not discarded: its files stay where they are (the app may read them late) and it is in the Cards page's
    /// History (⌥H) as long as Settings → Cards → History says, where it can be copied, dragged out again or put back;
    /// then housekeeping trashes it (expireTaken).
    /// `delivered`: the kind of app whose payload the drop got (nil: not sure); `noteFile`: the .md went with it;
    /// `landed` / `at`: the app it was dropped into and where (a screen point). A chat app (a browser, an Electron
    /// app, WeChat, QQ…) got the picture alone: the note is then pasted in after it (DragNoteFollowUp,
    /// record.smart_paste) — never in a code editor, whose focus may be source code. Where the note didn't go in after
    /// all (a code editor, the follow-up couldn't run, the app didn't read it, the Finder, not sure), the note goes on
    /// the clipboard (record.drag_copy_note; BlurtCore DragReceipt) and the
    /// toast says "⌘V to paste"; a rich app (it took the note from the rich item) and a terminal (path and note) leave the
    /// clipboard alone. "Undo" in the toast puts the card back on its thread (and the clipboard as it was, if nothing
    /// was copied since). `fromPanel`: dragged out of Recently Taken again (it is already off its thread; its days
    /// start over).
    func takeOut(_ s: Shot, fromPanel: Bool = false, delivered: DropClass? = nil, noteFile: Bool = false, landed: DropTarget? = nil,
                 at p: NSPoint? = nil) {
        guard let b = s.batch, !s.deleted else { return }
        if NoteBubble.shared.shot === s { NoteBubble.shared.cancel() }
        if !fromPanel { hanging.takeAway(s) }
        b.take(s, at: Snapper.now)
        takenChanged()
        // the follow-up paste, the safety net and what the toast says: the same for a main window row (DragOutEnd)
        DragOutEnd.finish(card: CardPasteboard.Card(image: s.kind == .shot ? s.bestURL : nil, note: s.copyText), delivered: delivered,
                          noteFile: noteFile, landed: landed, at: p, who: ["n": s.n]) { [weak self] d in
            self?.tookOut(s, b, fromPanel: fromPanel, delivered: delivered, noteFile: noteFile, d)
        }
    }

    /// Several cards dragged out as one (a ⌘-click selection) and taken by another app: they all leave their threads;
    /// in a chat app the notes are pasted after the files as one text, numbered by picture (CardTransfer.followUpNotes);
    /// where they didn't go in, that text goes on the clipboard. One toast ("Dragged out 3 cards · …"), one Undo for all.
    func takeOut(_ ss: [Shot], delivered: DropClass?, noteFile: Bool, landed: DropTarget?, at p: NSPoint?) {
        let shots = ss.filter { $0.batch != nil && !$0.deleted }
        if shots.count == 1 { return takeOut(shots[0], delivered: delivered, noteFile: noteFile, landed: landed, at: p) }
        guard !shots.isEmpty else { return }
        for s in shots {
            if NoteBubble.shared.shot === s { NoteBubble.shared.cancel() }
            hanging.takeAway(s)
            s.batch?.take(s, at: Snapper.now)
        }
        takenChanged()
        let cards = shots.map { CardExport.card($0).0 }
        let lead = CardPasteboard.Card(image: cards.compactMap(\.file).first, note: CardTransfer.followUpNotes(cards))
        DragOutEnd.finish(card: lead, delivered: delivered, noteFile: noteFile, landed: landed, at: p, who: ["n": shots.map(\.n)]) { [weak self] d in
            let key = DragReceipt.toastKey(d.outcome, hasNote: d.hasNote, noteCopied: d.noteCopied, noteFile: noteFile,
                                           noAccessibility: d.asksAccessibility)
            let text = Snapper.many(Loc.plural("capture.taken_out_many", table: "Capture", count: shots.count), Loc.t(key, table: "Capture"))
            emit(["event": "take_out", "n": shots.map(\.n), "note_copied": d.noteCopied, "delivered": delivered?.rawValue ?? NSNull(),
                  "note_pasted": d.notePasted, "outcome": d.outcome.rawValue, "toast": key])
            let saved = d.saved
            island.toast(DragOutEnd.toast(d, text: text, undo: { [weak self] in
                saved?.restore(capturePasteboard)
                for s in shots { self?.putBack(s) }
            }))
        }
    }

    /// Cards dropped on an item in the main window (v1.0.23): they went into it — off their threads, in Recently Taken
    /// (the item's Undo puts them back).
    func usedInItem(_ ss: [Shot]) {
        guard !ss.isEmpty else { return }
        for s in ss where s.batch != nil && !s.deleted {
            if NoteBubble.shared.shot === s { NoteBubble.shared.cancel() }
            hanging.takeAway(s)
            s.batch?.take(s, at: Snapper.now)
        }
        takenChanged()
    }

    /// ⌥-dragged out (v1.0.23): the cards stay on their threads, but what follows a drop still happens — the notes
    /// pasted after the pictures in a chat app, or put on the clipboard where they didn't go in. No Undo: nothing left.
    func copiedOut(_ ss: [Shot], delivered: DropClass?, noteFile: Bool, landed: DropTarget?, at p: NSPoint?) {
        let shots = ss.filter { $0.batch != nil && !$0.deleted }
        guard !shots.isEmpty else { return }
        let cards = shots.map { CardExport.card($0).0 }
        let lead = shots.count == 1 ? CardPasteboard.Card(image: shots[0].kind == .shot ? shots[0].bestURL : nil, note: shots[0].copyText)
            : CardPasteboard.Card(image: cards.compactMap(\.file).first, note: CardTransfer.followUpNotes(cards))
        DragOutEnd.finish(card: lead, delivered: delivered, noteFile: noteFile, landed: landed, at: p, who: ["n": shots.map(\.n), "kept": true]) { d in
            let key = DragReceipt.toastKey(d.outcome, hasNote: d.hasNote, noteCopied: d.noteCopied, noteFile: noteFile,
                                           noAccessibility: d.asksAccessibility)
            let text = shots.count > 1 ? Snapper.many(Loc.plural("capture.taken_out_many", table: "Capture", count: shots.count),
                                                      Loc.t(key, table: "Capture")) : Loc.t(key, table: "Capture")
            emit(["event": "copied_out", "n": shots.map(\.n), "outcome": d.outcome.rawValue, "toast": key])
            island.toast(DragOutEnd.toast(d, text: text, undo: nil))
        }
    }

    /// A single card's toast said of several: "Dragged out 3 cards" in place of its first part ("Dragged out · picture
    /// and note" → "Dragged out 3 cards · picture and note"), what follows kept.
    static func many(_ head: String, _ single: String) -> String {
        var lines = single.components(separatedBy: "\n")
        let parts = lines[0].components(separatedBy: " · ")
        lines[0] = ([head] + parts.dropFirst()).joined(separator: " · ")
        return lines.joined(separator: "\n")
    }

    /// A voice card let go of over a chat app's window (VoiceCardDrop): the app took the drop (its message box), or
    /// Blurt pastes the words into that window's composer — the shot cards' follow-up (DragNoteFollowUp: the window
    /// forward, the composer focused, one paste, the clipboard back). Can't: the words on the clipboard. Either way the
    /// card has been used ("Pasted into Claude · Undo").
    /// `wordsWithheld`: the drag carried no words over that window (Feishu / Lark: Blurt pastes them, taken or not).
    func takeOutVoice(_ s: Shot, fromPanel: Bool = false, landed t: DropTarget, at p: NSPoint, accepted: Bool, wordsWithheld: Bool = false) {
        guard let b = s.batch, !s.deleted else { return }
        if NoteBubble.shared.shot === s { NoteBubble.shared.cancel() }
        if !fromPanel { hanging.takeAway(s) }
        b.take(s, at: Snapper.now)
        takenChanged()
        let app = DropProbe.appName(t) ?? Loc.t("capture.voice_drop.that_app", table: "Capture")
        let plan = VoiceCardDrop.plan(cls: t.cls, kind: t.kind, accepted: accepted, words: s.copyText, enabled: SmartPaste.enabled,
                                      accessibility: SmartPaste.accessibility,
                                      secureInput: !DictationInsert.testMode && IsSecureEventInputEnabled(),
                                      swallows: VoiceCardDrop.swallowsTextDrop(bundleID: t.bundleID), wordsWithheld: wordsWithheld)
        emit(["event": "voice_drop_plan", "n": s.n, "bundle": t.bundleID ?? NSNull(), "kind": t.kind.rawValue, "app": app,
              "accepted": accepted, "words_withheld": wordsWithheld, "plan": "\(plan)"])
        // `pasted`: the words went in (or their keys did: VoiceCardDrop.outcome); `copy`: the words on the clipboard —
        // the safety net, said only when nothing was pasted
        let done = { [weak self] (pasted: Bool, copy: String?) in
            guard let self = self else { return }
            let saved = copy.flatMap { DragClipboard.putNote($0, on: capturePasteboard) }
            let key = pasted ? "capture.voice_drop.pasted" : saved != nil ? "capture.voice_drop.copied" : "capture.taken_out"
            emit(["event": "take_out", "n": s.n, "session": b.dir.path, "voice": true, "pasted": pasted, "note_copied": saved != nil,
                  "accepted": accepted, "from_panel": fromPanel, "app": app, "toast": key])
            var toast = Island.Toast(text: Loc.t(key, table: "Capture", app),
                                     actionTitle: fromPanel ? nil : Loc.t("capture.undo", table: "Capture")) { [weak self] in
                saved?.restore(capturePasteboard)
                self?.putBack(s)
            }
            if fromPanel { toast.action = nil }
            toast.seconds = saved != nil ? 5 : 4
            island.toast(toast)
        }
        switch plan {
        case .none: done(accepted, nil)
        case .copy(let w): done(false, w)
        case .paste(let w):
            DragNoteFollowUp.run(note: w, target: t, at: p) { r in
                let o = VoiceCardDrop.outcome(r)
                done(r != .notSent, o.copyWords ? w : nil)
            }
        }
    }

    /// The rest of a take-out (DragOutEnd did the paste and the safety net): the toast saying what went in — with
    /// Undo, or once a session Allow… when the note wasn't pasted for lack of Accessibility (BA-54).
    private func tookOut(_ s: Shot, _ b: ShotBatch, fromPanel: Bool, delivered: DropClass?, noteFile: Bool, _ d: DragOutEnd.Done) {
        let hasNote = s.kind == .shot && s.copyText != nil
        let key = DragReceipt.toastKey(d.outcome, hasNote: hasNote, noteCopied: d.noteCopied, noteFile: noteFile,
                                       noAccessibility: d.asksAccessibility)
        emit(["event": "take_out", "n": s.n, "session": b.dir.path, "note_copied": d.noteCopied, "from_panel": fromPanel,
              "delivered": delivered?.rawValue ?? NSNull(), "note_pasted": d.notePasted, "note_file": noteFile,
              "outcome": d.outcome.rawValue, "toast": key, "asks_accessibility": d.asksAccessibility])
        let saved = d.saved
        island.toast(DragOutEnd.toast(d, text: Loc.t(key, table: "Capture"), undo: fromPanel ? nil : { [weak self] in
            saved?.restore(capturePasteboard)
            self?.putBack(s)
        }))
    }

    /// Back on its thread (Undo after a drag-out, "Put Back" in Recently Taken): a card again. `from`: where it flies
    /// up from (a row of the panel, screen rect).
    func putBack(_ s: Shot, from: NSRect? = nil) {
        guard let b = s.batch, !s.deleted, s.taken != nil else { return }
        b.untake(s)
        emit(["event": "put_back", "n": s.n, "session": b.dir.path])
        if !cardBatches.contains(where: { $0 === b }) { b.onChange = { hanging.refresh() }; cardBatches.append(b) }
        hanging.catchCapture(s, from: from)
        takenChanged()
    }

    /// Ephemeral screenshot kept in `~/.yapper/cache/ephemeral/` after a Copy Only snap, so the 5 s toast's
    /// "Save as Item" action can retroactively file it without ever creating an item up front.
    private struct EphemeralSnap {
        let imageURL: URL
        let scale: CGFloat
        let region: CGRect
        let text: String?
        let said: String?
        let itemKind: NoteKind?
        let wall: Double
        let voiceTakeID: String?
    }
    private var lastEphemeral: EphemeralSnap?
    private static let ephemeralTTL: TimeInterval = 24 * 60 * 60
    static var ephemeralCacheDir: URL { BlurtPaths.home.appendingPathComponent("cache/ephemeral") }

    /// Deletes Copy Only temporary PNGs older than 24 hours from `~/.yapper/cache/ephemeral/`.
    static func sweepEphemeralCache() {
        let dir = ephemeralCacheDir
        let fm = FileManager.default
        guard let urls = try? fm.contentsOfDirectory(at: dir, includingPropertiesForKeys: [.contentModificationDateKey],
                                                     options: [.skipsHiddenFiles]) else { return }
        let cutoff = Date().addingTimeInterval(-ephemeralTTL)
        for u in urls {
            let mtime = (try? u.resourceValues(forKeys: [.contentModificationDateKey]))?.contentModificationDate
            if let mtime, mtime < cutoff { try? fm.removeItem(at: u) }
        }
    }

    /// Copy Only (`仅复制` toggle / `⌘↩` / InkStage strip copy): copies the picture (marked if inked) and note
    /// directly to the clipboard without creating an item, hanging card, or Team Cloud sync record. Spoken voice notes
    /// still run through unified Dictation ASR + polish with `project_id = NULL` (Unassigned), and the 5 s island toast
    /// offers a "Save as Item" fallback backed by `~/.yapper/cache/ephemeral/`.
    func copyOnlyAndFinish(_ s: Shot) {
        guard let b = s.batch, !s.deleted else { return }
        Self.sweepEphemeralCache()
        let fm = FileManager.default
        let dir = Self.ephemeralCacheDir
        try? fm.createDirectory(at: dir, withIntermediateDirectories: true)
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyyMMdd-HHmmss-SSS"
        let ephPNG = dir.appendingPathComponent("snap-\(f.string(from: Date()))-\(ShotBatch.name(s.n)).png")
        var wroteImg = false
        if let marked = s.markedURL, fm.fileExists(atPath: marked.path) {
            wroteImg = (try? fm.copyItem(at: marked, to: ephPNG)) != nil
        } else if let img = s.full, let data = pngData(img, scale: s.scale) {
            // Prefer the in-memory CGImage so a fast ⌘↩ never races b.add's async PNG write on disk.
            wroteImg = (try? data.write(to: ephPNG, options: .atomic)) != nil
        } else if let raw = s.url, fm.fileExists(atPath: raw.path) {
            wroteImg = (try? fm.copyItem(at: raw, to: ephPNG)) != nil
        } else if let img = s.image(), let data = pngData(img, scale: s.scale) {
            wroteImg = (try? data.write(to: ephPNG, options: .atomic)) != nil
        }
        // Mark ephemeral immediately so it never flashes as a hanging card while voice transcription runs.
        s.ephemeral = true
        // Voice notes in Copy Only mode archive as Unassigned (`project_id = NULL`).
        s.project = nil
        syncFinalizedVoiceProject(for: s, forceProjectID: .some(nil))
        let waitingForVoice = s.needsWords
        if waitingForVoice { quietWords.insert(ObjectIdentifier(s)) }
        // Immediately mark deleted on disk and remove image files quietly (keep wav until ASR completes).
        b.discardQuietly(s, keepVoice: waitingForVoice, markInMemory: !waitingForVoice)
        let finishCopy = { [weak self] in
            if waitingForVoice { b.discardQuietly(s) }
            let note = CardNote.merged(typed: s.text, said: s.said)
            let voiceFailed = waitingForVoice && CardNote.clean(s.said) == nil && note == nil
            var items: [NSPasteboardItem]? = nil
            if wroteImg {
                if let note, let rawData = try? Data(contentsOf: ephPNG), let withMeta = PNGText.withText(rawData, text: note) {
                    try? withMeta.write(to: ephPNG, options: .atomic)
                }
                let card = CardPasteboard.Card(image: ephPNG, note: note, noteFile: nil, ref: nil)
                let part = CardRich.Part(image: ephPNG, note: note, scale: s.scale)
                items = CardExport.copy(cards: [(card, part)])
            }
            emit(["event": "snap_copied", "n": s.n, "ok": items != nil, "copy_only": true, "note": note ?? NSNull(),
                  "voice_failed": voiceFailed, "types": (items?.first?.types ?? []).map(\.rawValue)])
            guard let self = self else { return }
            let snap: EphemeralSnap? = wroteImg
                ? EphemeralSnap(imageURL: ephPNG, scale: s.scale, region: s.regionRect ?? .zero,
                                text: s.text, said: s.said, itemKind: s.itemKind, wall: s.wall,
                                voiceTakeID: s.finalizedVoice?.takeID)
                : nil
            if let snap { self.lastEphemeral = snap }
            if items != nil, let snap {
                let key = note != nil ? "capture.card.copied_image_text"
                    : voiceFailed ? "capture.card.copied_image_voice_failed"
                    : "capture.card.copied"
                var toast = Island.Toast(text: Loc.t(key, table: "Capture"),
                                         actionTitle: Loc.t("capture.card.save_as_item", table: "Capture")) { [weak self] in
                    self?.saveEphemeralAsItem(snap)
                }
                toast.key = "snap_copied"
                toast.icon = voiceFailed ? .warning : .check
                toast.seconds = 5
                island.toast(toast)
            } else if let snap {
                var toast = Island.Toast(text: Loc.t("capture.card.copy_failed", table: "Capture"),
                                         actionTitle: Loc.t("capture.card.save_as_item", table: "Capture")) { [weak self] in
                    self?.saveEphemeralAsItem(snap)
                }
                toast.key = "snap_copied"
                toast.icon = .warning
                toast.seconds = 5
                island.toast(toast)
            } else {
                island.toast(Loc.t("capture.card.copy_failed", table: "Capture"), key: "snap_copied", icon: .warning, seconds: 4)
            }
        }
        if waitingForVoice {
            var working = Island.Toast(text: Loc.t("capture.card.recognizing", table: "Capture"), actionTitle: nil, action: nil)
            working.key = "snap_copied"
            working.working = true
            working.seconds = 180
            island.toast(working)
            fetchWords(s) { _ in finishCopy() }
        } else {
            finishCopy()
        }
    }

    /// Fallback action on the Copy Only toast ("Save as Item"): files the ephemeral screenshot into the current
    /// writable cloud project (or hangs it as a card if unassigned).
    private func saveEphemeralAsItem(_ e: EphemeralSnap) {
        guard lastEphemeral?.imageURL == e.imageURL else { return }
        lastEphemeral = nil
        guard let img = loadCGImage(e.imageURL) else { return }
        let p = target
        let b = openBatch(for: p)
        let n = b.reserve()
        let projectID: String? = (!p.isInbox && p.canEdit) ? p.id
            : ((Capability.projectsShown && TeamAuthStore.currentCredentials() != nil) ? "inbox" : nil)
        _ = b.add(n: n, image: img, scale: e.scale, region: e.region, t: nil, project: projectID,
                  wall: Date(timeIntervalSince1970: e.wall)) { [weak self] saved in
            guard let self = self else { return }
            saved.text = e.text
            saved.said = e.said
            saved.itemKind = e.itemKind
            b.save(saved)
            if let tid = e.voiceTakeID, let serverPID = Self.serverProjectID(for: saved) {
                Dictation.moveVoiceMemoAsset(takeID: tid, projectID: serverPID)
            }
            if saved.project == nil {
                hanging.catchCapture(saved, from: island.frameOnScreen)
            }
            self.settled(saved)
        }
    }

    /// How long History keeps a used card: Settings → Cards → History (record.cards.history_days: 7, 30, -1 = until
    /// deleted; BlurtCore TakenCaptures).
    static var historyDays: Int { TakenCaptures.days(record: recordConfig()) }

    /// Recently Taken (the Cards page's History): captures dragged out or pasted within History's days, newest first.
    var recentlyTaken: [Shot] {
        let now = Snapper.now, days = Snapper.historyDays
        return cardBatches.flatMap { $0.live.filter { s in s.taken.map { TakenCaptures.isRecent(taken: $0, now: now, days: days) } ?? false } }
            .sorted { ($0.taken ?? 0, $0.n) > ($1.taken ?? 0, $1.n) }
    }

    /// Something used has gone after its days (or was deleted from History): it is in the Trash — the empty History
    /// section of the Cards page says so.
    var takenExpiredAny: Bool { cardBatches.contains { $0.shots.contains { $0.deleted && $0.taken != nil } } }

    /// Housekeeping: a capture used longer ago than History keeps them (7 days by default; never with Forever) goes to
    /// the Trash (files, its out/ folder; `{"n","deleted":true}`).
    /// Test runs (a scratch BLURT_HOME) never fill the user's own Trash: the files go to $BLURT_HOME/trash.
    @discardableResult
    func expireTaken() -> Int {
        Self.sweepEphemeralCache()
        let now = Snapper.now, days = Snapper.historyDays
        var n = 0
        let env = ProcessInfo.processInfo.environment
        let scratchTrash: URL? = env["BLURT_TEST_COMMANDS"] == "1" ? BlurtPaths.home.appendingPathComponent("trash") : nil
        for b in cardBatches {
            for s in b.live where s.taken.map({ TakenCaptures.isExpired(taken: $0, now: now, days: days) }) ?? false {
                b.delete(s, into: scratchTrash)
                emit(["event": "taken_expired", "n": s.n, "session": b.dir.path])
                n += 1
            }
        }
        if n > 0 { takenChanged() }
        return n
    }

    private func takenChanged() {
        NotificationCenter.default.post(name: .blurtTakenChanged, object: nil, userInfo: ["count": recentlyTaken.count])
    }

    /// Now (seconds since 1970) — scripted checks move the clock (test command `clock SECONDS`) to see History's days pass.
    static var now: Double { Date().timeIntervalSince1970 + clockOffset }
    static var clockOffset: Double = 0
    private var expiryTimer: Timer?

    /// A voice note's words, if they are not there yet (a card dragged before they were written down).
    func wantWords(_ s: Shot) {
        guard s.voice != nil, s.said == nil else { return }
        if s.transcription == .failed { s.transcription = .idle }      // asked again: one more try
        transcribe(s) { _ in }
    }

    private func undoDiscard(_ s: Shot, trashed: [URL: URL]) {
        guard let b = s.batch, s.deleted else { return }
        b.undelete(s, from: trashed)
        emit(["event": "undo_discard", "n": s.n, "session": b.dir.path])
        hanging.catchCapture(s, from: nil)
        settled(s)
    }

    private func process(_ b: ShotBatch, _ ns: [Int], project: String?) {
        b.sync {
            emit(["event": "process", "session": b.dir.path, "captures": ns, "project": project ?? NSNull()])
            _ = AppEnvironment.process?(b.dir, ns, project)
        }
    }

    /// Cards come back after a restart: every shots batch with unassigned captures, however old (a card waits until
    /// the user does something with it; v0.8.6 looked at the last 30 days only and older cards vanished) — in the
    /// inbox, and in the projects (captures taken there without a note). Only a batch whose shots.jsonl still holds a
    /// card is loaded (BlurtCore CardBatches: its pictures are read only then).
    func restore() {
        let store = ProjectStore.shared
        let dirs = ([store.inbox] + store.projects).flatMap { p -> [URL] in
            let root = p.store.appendingPathComponent("sessions")
            return ((try? FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil)) ?? [])
                .filter { $0.lastPathComponent.hasSuffix("-shots") }
        }.sorted { $0.lastPathComponent < $1.lastPathComponent }
        var unsettled: [Shot] = []
        for d in dirs where !cardBatches.contains(where: { canonicalPath($0.dir) == canonicalPath(d) }) {
            let raw = (try? String(contentsOf: d.appendingPathComponent("shots.jsonl"), encoding: .utf8)) ?? ""
            // left half-done by a quit or a crash (v0.9): a project capture never filed, a voice note's wav without its line
            let filed = Set((Snapper.batchJSON(d)["local"] as? [String: Any])?.keys.map { $0 } ?? [])
            let unfiled = CaptureRestore.unfiled(jsonl: raw, filed: filed)
            var files = (try? FileManager.default.contentsOfDirectory(atPath: d.appendingPathComponent("shots").path)) ?? []
            // voice notes cancelled with Esc whose Undo a quit cut short: discarded, as the user asked
            if files.contains(where: VoiceDiscard.isParked) {
                VoiceDiscard.sweep(d.appendingPathComponent("shots"))
                files.removeAll(where: VoiceDiscard.isParked)
            }
            let orphans = CaptureRestore.orphanVoices(files: files, known: Set(CaptureRestore.fold(raw).keys))
            // cards, and captures dragged out (Recently Taken — or past their days, for expireTaken)
            guard CardBatches.holdsCards(jsonl: raw) || !unfiled.isEmpty || !orphans.isEmpty,
                  let b = ShotBatch.load(d) ?? (orphans.isEmpty ? nil : ShotBatch(dir: d, inRecording: false)) else { continue }
            VoiceRetake.sweep(d.appendingPathComponent("shots"))
            let back = orphans.compactMap { recoverVoice($0, in: b) }
            let pending = unfiled.compactMap { n in b.live.first { $0.n == n } } + back
            guard b.live.contains(where: { $0.isCard || $0.taken != nil }) || !pending.isEmpty else { continue }
            b.onChange = { hanging.refresh() }
            cardBatches.append(b)
            if !pending.isEmpty { emit(["event": "restore_unsettled", "session": d.path, "unfiled": unfiled, "voices": orphans]) }
            unsettled += pending
        }
        hanging.refresh(quiet: true)
        expireTaken()
        takenChanged()
        expiryTimer?.invalidate()
        expiryTimer = Timer.scheduledTimer(withTimeInterval: 3600, repeats: true) { [weak self] _ in self?.expireTaken() }
        // a spoken note left without words (the app quit first, or an older version skipped it): its words now — or,
        // if it holds none, it is dropped — and a capture left on its way into a project goes on there. One after
        // another (not a model process per card at launch).
        let wanting = cards.filter(\.needsWords)
        settleInTurn(wanting + unsettled.filter { u in !wanting.contains { $0 === u } })
    }

    private func settleInTurn(_ shots: [Shot]) {
        guard let s = shots.first else { return }
        let next = { [weak self] in self?.settleInTurn(Array(shots.dropFirst())) }
        guard s.needsWords else { settled(s); next(); return }
        quietWords.insert(ObjectIdentifier(s))
        transcribe(s) { [weak self] _ in self?.settled(s); next() }
    }

    /// A voice note's wav that never got its shots.jsonl line (Blurt quit or crashed while it listened): its header is
    /// written from the file's size (BlurtCore WavRepair) and it comes back — into the batch's project, else as a card.
    private func recoverVoice(_ n: Int, in b: ShotBatch) -> Shot? {
        let url = b.shotsDir.appendingPathComponent("\(ShotBatch.name(n)).wav")
        guard let size = (try? FileManager.default.attributesOfItem(atPath: url.path))?[.size] as? Int,
              let fh = try? FileHandle(forUpdating: url) else { return nil }
        defer { try? fh.close() }
        let head = fh.readData(ofLength: 8192)
        guard let start = WavRepair.dataStart(header: head), size > start else { return nil }
        if let fixed = WavRepair.repair(header: head, fileSize: size) {
            try? fh.seek(toOffset: 0)
            fh.write(fixed)
        }
        let seconds = Double(size - start) / (NoteVoice.rate * 2)       // 16 kHz, 16-bit mono (NoteVoice)
        let project = b.meta["project"] as? String
        emit(["event": "voice_recovered", "n": n, "session": b.dir.path, "seconds": (seconds * 10).rounded() / 10,
              "project": project ?? NSNull()])
        let s = b.addVoice(n: n, duration: seconds, project: project)
        if project == nil { hanging.catchCapture(s, from: island.frameOnScreen) }
        return s
    }

    /// batch.json of a session ({} when there is none): its "local" ids say which captures captures.py filed.
    static func batchJSON(_ dir: URL) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: Data(contentsOf: dir.appendingPathComponent("batch.json")))) as? [String: Any] ?? [:]
    }

    // MARK: quitting

    /// Blurt is quitting: the open note is saved, a voice note finished (its wav closed, its line written), words,
    /// filings and ⌥T translations under way get a moment (`cap`), and every batch's shots.jsonl is flushed — then `done`. What is still
    /// on its way is picked up at the next launch (restore).
    func prepareForQuit(cap: Double = 3, _ done: @escaping () -> Void) {
        VoiceInput.shared.finishForQuit()
        NoteBubble.shared.commitNow()
        let until = Date().addingTimeInterval(cap)
        let text = ScreenTextCopy.shared
        emit(["event": "quit_wait", "words": pendingWords.count, "filing": filing, "translating": text.inFlight.count])
        // a run-loop timer in the common modes, not the main queue: AppKit waits for the reply in a modal loop, and
        // a quit that came from a main-queue block (a signal, a scripted command) never gets the main queue back
        let t = Timer(timeInterval: 0.1, repeats: true) { [weak self] t in
            guard let self = self else { t.invalidate(); return done() }
            guard (self.pendingWords.isEmpty && self.filing == 0 && text.inFlight.isEmpty) || Date() >= until else { return }
            t.invalidate()
            emit(["event": "quit_ready", "words": self.pendingWords.count, "filing": self.filing, "translating": text.inFlight.count])
            // an ⌥T still on its way: what was read is kept, marked interrupted (it went without a trace)
            text.keepInterrupted()
            for b in self.cardBatches + Array(self.open.values) { b.flush() }       // every shots.jsonl line is on disk
            done()
        }
        RunLoop.main.add(t, forMode: .common)
    }

    // MARK: the system's own screenshots (⌘⇧3/4/5), optional

    var collecting: Bool { recordConfig()["collect_system_shots"] as? Bool ?? false }

    func screenshotFolder() -> URL {
        let d = UserDefaults(suiteName: "com.apple.screencapture")?.string(forKey: "location")
        let p = (d.map { ($0 as NSString).expandingTildeInPath }).flatMap { FileManager.default.fileExists(atPath: $0) ? $0 : nil }
        return URL(fileURLWithPath: p ?? (NSHomeDirectory() + "/Desktop"))
    }

    func syncCollector() {
        collectTimer?.invalidate()
        collectTimer = nil
        guard collecting else { return }
        let folder = screenshotFolder()
        let since = Date()
        collectSeen = Set((try? FileManager.default.contentsOfDirectory(atPath: folder.path)) ?? [])
        collectTimer = Timer.scheduledTimer(withTimeInterval: 1.5, repeats: true) { [weak self] _ in self?.scanScreenshots(folder, since: since) }
    }

    private func scanScreenshots(_ folder: URL, since: Date) {
        guard let app = app, app.rec == nil else { return }
        let names = (try? FileManager.default.contentsOfDirectory(atPath: folder.path)) ?? []
        for name in names where !collectSeen.contains(name) {
            collectSeen.insert(name)
            let url = folder.appendingPathComponent(name)
            guard ["png", "jpg", "jpeg", "heic"].contains(url.pathExtension.lowercased()), !name.hasPrefix("."),
                  let attrs = try? FileManager.default.attributesOfItem(atPath: url.path),
                  (attrs[.creationDate] as? Date ?? .distantPast) >= since, isScreenCapture(url),
                  let img = loadCGImage(url) else { continue }
            let p = target
            let b = openBatch(for: p)
            let n = b.reserve()
            let scale = NSScreen.main?.backingScaleFactor ?? 2
            let sz = CGSize(width: CGFloat(img.width) / scale, height: CGFloat(img.height) / scale)
            let shot = b.add(n: n, image: img, scale: scale, region: CGRect(origin: .zero, size: sz), t: nil, project: p.isInbox ? nil : p.id)
            shot.region = []        // unknown: taken by the system
            hanging.catchCapture(shot, from: nil)
            settled(shot)
        }
    }

    private func isScreenCapture(_ url: URL) -> Bool {
        if let item = MDItemCreateWithURL(nil, url as CFURL),
           let v = MDItemCopyAttribute(item, "kMDItemIsScreenCapture" as CFString) as? Bool { return v }
        // Spotlight not indexed yet: the name macOS gives a screenshot in the user's language
        let n = url.lastPathComponent.lowercased()
        return Self.screenshotPrefixes.contains { n.hasPrefix($0) }
    }

    private static let screenshotPrefixes = [
        "screenshot", "screen shot", "截屏", "屏幕快照", "螢幕截圖", "スクリーンショット", "스크린샷", "bildschirmfoto",
        "capture d’écran", "capture d'écran", "captura de pantalla", "captura de tela", "schermata", "schermafbeelding",
        "skärmavbild", "skærmbillede", "skjermbilde", "näyttökuva", "zrzut ekranu", "снимок экрана", "ekran resmi",
    ]
}

let snapper = Snapper()
