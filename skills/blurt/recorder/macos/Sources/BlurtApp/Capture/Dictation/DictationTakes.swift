// Dictation's takes in flight (docs/design/dictation.md §Takes in flight): what happens between a take's stop and
// its text being in. The rules are BlurtCore's (DictationTakeFlow.swift: DictationPasteQueue, DictationTips,
// DictationASRFailure); this acts on them.
//
//  • the stop frees the key at once: each stopped take is a `DictationTake` with everything its text needs (the app
//    it started in, the style, the context, its stream), and a tap starts the next take while this one is still being
//    transcribed or polished. The takes are pasted in the order they were said, one paste at a time;
//  • a take is pasted only into the app it started in: when the user moved to another app meanwhile (a slow take), the
//    text is copied and the island says "Copied — paste with ⌘V", and a queued Return is dropped;
//  • after the stop, the live panel shows the text actually typed for about 1.5 s — what a double tap would send;
//  • Esc (or the menu's Cancel) while a take is on its way stops it: never pasted, its Return dropped — with Undo on
//    "Cancelled" for a few seconds (an Esc meant for the app in front shouldn't cost the take), its audio kept until then;
//  • recognition failed (no model, a model that didn't answer, an error): the take keeps its audio and a history
//    row, the island says what failed and that the recording was kept, with Retry (or Download… when a model or the
//    VAD is missing — once it is there, the island offers Retry for that take). Never "nothing heard";
//  • ⌥L while a take is on its way is for that take (DictationReformatAfterPaste): it runs when that take is in,
//    and goes with it when it is cancelled, fails or heard nothing;
//  • the once-a-day notices (a polish or speech model fell back), the quiet tips of the first takes, what a skipped
//    Return or a press the mode doesn't use means.
// The team account manages the models. The standalone UI harness can also exercise local speech downloads.
import AppKit
import BlurtCore
import Combine

/// Recovery actions shared by speech recognition, polish, and translation.
enum CaptureAccountAction {
    case signIn, account

    var titleKey: String { self == .signIn ? "dictation.toast.team_auth.action" : "dictation.toast.team_quota.action" }

    func open() {
        Task { @MainActor in
            if self == .account {
                AppEnvironment.settings?.show(pane: "account")
                return
            }
            AppEnvironment.mainWindow?.show()
            let auth = TeamAuthStore.shared
            guard !auth.signingIn, !auth.serverURL.isEmpty else { return }
            do {
                try await auth.signInWithOIDC(serverURL: auth.serverURL)
            } catch is CancellationError {
                return
            } catch {
                island.toast(error.localizedDescription, key: "team.sign_in", icon: .warning,
                             actionTitle: T(titleKey), action: open)
            }
        }
    }
}

/// A take that stopped listening, on its way to the cursor.
final class DictationTake {
    let id: String
    /// the app in front at the key-down, and what "the same app" is compared by at paste time (the text goes into the
    /// app in front then all the same, a double tap's Return after it; `appChanged` is logged and keeps a switch from
    /// being remembered). `historyKey`: a retry
    /// from the history, which has no app
    let front: NSRunningApplication?
    let frontKey: String
    static let historyKey = "history"
    let started: Date
    let duration: Double
    let wav: URL
    let context: DictationContext?
    let polishTried: Bool
    let keyUp: CFTimeInterval
    // the style as the take ended (DictationStyles.swift)
    let style: DictationStyleRouter.Decision?
    let explicit: (style: DictationStyle, source: DictationStyleSource)?
    let toggles: Int
    let bundle: String?
    /// its words under the island (LiveTranscript's session)
    let liveSession: Int
    let stream: DictationStream
    /// Structured / Auto: one structuring pass at the end
    let structure: Bool
    /// translated at the end (DictationTranslating.swift); nil: typed as said
    var translate: DictationStream.TranslateJob?
    var stage: Dictation.Phase = .transcribing
    /// a double tap came for it: Return once it is pasted (the island's ears say "sending" meanwhile: Dictation.sendQueued)
    var sendAfterPaste = false { didSet { if sendAfterPaste != oldValue { island.dictationChanged() } } }
    var cancelled = false
    /// Esc came while it polished: it goes in as heard (DictationStream.skipPolish)
    var skippedPolish = false
    /// "Still polishing… Type Now" was said for it
    var slowSaid = false
    var result: DictationStream.Result?
    /// recognition failed with this (DictationASRFailure.code): kept for Retry
    var failure: String?
    /// the mic's levels while it listened: "nothing heard" names a silent mic by them (NothingHeard)
    var levels: [Float] = []
    /// the mic it listened with (Dictation.micName as it stopped): a phone's, or one of this Mac's
    var mic: String?
    /// what ⇧ / ⌘ switched while it listened: remembered for its app once the text is in (DictationRemembering)
    var switches: DictationSwitches?

    init(id: String, front: NSRunningApplication?, frontKey: String, started: Date, duration: Double, wav: URL,
         context: DictationContext?, polishTried: Bool, keyUp: CFTimeInterval, style: DictationStyleRouter.Decision?,
         explicit: (style: DictationStyle, source: DictationStyleSource)?, toggles: Int, bundle: String?,
         liveSession: Int, stream: DictationStream, structure: Bool) {
        self.id = id; self.front = front; self.frontKey = frontKey; self.started = started; self.duration = duration
        self.wav = wav; self.context = context; self.polishTried = polishTried; self.keyUp = keyUp; self.style = style
        self.explicit = explicit; self.toggles = toggles; self.bundle = bundle; self.liveSession = liveSession
        self.stream = stream; self.structure = structure
    }
}

extension Dictation {
    // The island's toast keys for dictation (Island.toast / BlurtCore ToastQueue: a toast with the same key replaces
    // the one showing at once; different keys queue, newest first, and an Undo or Retry pushed out comes back).
    // `Dictation.toastKey` ("dictation") is what the island says about the last take — reformat's Undo, the list chip,
    // "nothing heard", "copied": a new take drops them (Dictation.start), with the tips (`tipToastKey`) and the
    // 5-minute limit (not the once-a-day notices, `noticeToastKey`); ⇧'s style line goes when the take stops
    // listening (BlurtCore DictationToastKeys has the rule).
    // The others are kept across a new take.
    static let toastKey = DictationToastKeys.take
    /// "no speech model · Download…" and "the model is ready · Retry": the newest says what is true now.
    static let modelToastKey = DictationToastKeys.model
    /// ⇧'s style line while a take listens: a second ⇧ replaces it (and it never takes the place of the last take's
    /// Undo or "copied", which keep their own key).
    static let styleToastKey = DictationToastKeys.style
    /// "Cancelled · Undo" for takes stopped on their way: a second Esc's replaces it; a new take doesn't drop it.
    static let cancelToastKey = DictationToastKeys.cancel
    /// "Recognition failed · Retry" for one take: its own key, so two failed takes each keep their Retry.
    static func failedToastKey(_ id: String) -> String { "dictation.failed.\(id)" }
    /// Once-a-day notices with a button (passive: they wait behind replies; a new take keeps them).
    static let noticeToastKey = DictationToastKeys.notice
    /// The first takes' tips (passive): a new take drops them.
    static let tipToastKey = DictationToastKeys.tip
    /// "Still recognising… Esc to cancel": up while a slow take is on its way, gone when it lands or is cancelled.
    static let slowToastKey = DictationToastKeys.slow
    /// What a listening take says about itself ("still listening", the 5-minute limit): a new take drops it.
    static let listeningToastKey = DictationToastKeys.listening

    // MARK: the line of takes

    /// A take stopped: it joins the line and its last piece goes to the models.
    func enqueue(_ take: DictationTake) {
        takes[take.id] = take
        queue.add(take.id)
        take.stream.setContext(take.context)
        take.stream.onStage = { [weak self, weak take] stage in
            guard let self = self, let take = take, !take.cancelled else { return }
            let was = take.stage
            take.stage = stage == "polish" ? .polishing : .transcribing
            self.updatePhase()
            // the way out follows the stage: a take that was slow to recognise said "Esc to cancel"; once it only
            // waits for polish, the island says so with "Type now" (2026-11-23: a busy GPU made both slow, and the
            // only line shown was the one that throws the take away)
            if was != .polishing, take.stage == .polishing { self.slowPolishHint(take) }
        }
        updatePhase()
        take.stream.finish(keyUp: take.keyUp, structure: take.structure, onlyForLists: take.style?.style == .auto,
                           translate: take.translate) { [weak self] r in
            self?.landed(take, r)
        }
        // a take that is slow to come (a model loading, a server that stopped answering) says so after a few seconds,
        // with the way out — not only moving dots (v0.9 dogfood: 20 s of dots, and the user dictated it again)
        DispatchQueue.main.asyncAfter(deadline: .now() + Dictation.slowAfter) { [weak self, weak take] in
            guard let self = self, let take = take, self.takes[take.id] === take, !take.cancelled, take.result == nil,
                  take.failure == nil else { return }
            if take.stage == .polishing, take.slowSaid { return }     // the polish hint is up already
            emit(["event": "dictation_slow", "id": take.id, "stage": take.stage.rawValue])
            if take.stage == .polishing { take.slowSaid = true; self.showSlowPolish() }
            else { self.toast("dictation.toast.slow.asr", Dictation.cancelKey.label, key: Dictation.slowToastKey, seconds: 60) }
        }
    }

    /// How long after the stop a take still on its way says so (and how to cancel it).
    static let slowAfter = 3.0
    /// How long polish may take before the island offers to type the take as heard (the usual polish is 0.1–0.4 s).
    static let slowPolishAfter = 1.0

    /// A take has just reached polish: once it has waited `slowPolishAfter` there (or at once, when it was already slow to
    /// recognise), the island offers to type it as heard.
    private func slowPolishHint(_ take: DictationTake) {
        let late = CACurrentMediaTime() - take.keyUp >= Dictation.slowAfter
        DispatchQueue.main.asyncAfter(deadline: .now() + (late ? 0 : Dictation.slowPolishAfter)) { [weak self, weak take] in
            guard let self = self, let take = take, self.takes[take.id] === take, !take.cancelled, take.result == nil,
                  take.failure == nil, take.stage == .polishing, !take.skippedPolish else { return }
            emit(["event": "dictation_slow", "id": take.id, "stage": "polishing", "late": late])
            take.slowSaid = true
            self.showSlowPolish()
        }
    }

    /// "Still polishing… Esc types it as heard · Type Now": the button (or a click on the line) does what Esc does.
    private func showSlowPolish() {
        let fmt = Loc.string("dictation.toast.slow.polish", table: "Dictation")
        var t = Island.Toast(text: String(format: fmt, locale: Loc.locale, Dictation.cancelKey.label),
                             actionTitle: Loc.string("dictation.toast.slow.polish.now", table: "Dictation"),
                             action: { [weak self] in self?.skipPolishing(via: "island") })
        t.seconds = 60
        t.icon = .keyboard
        t.key = Dictation.slowToastKey
        island.toast(t)
    }

    /// The takes still polishing go in as heard, without waiting for the polish (DictationStream.skipPolish). Returns
    /// their ids.
    @discardableResult
    func skipPolishing(via: String) -> [String] {
        var ids: [String] = []
        for id in queue.ids where id != queue.delivering {
            guard let t = takes[id], t.stage == .polishing, t.result == nil, t.failure == nil, !t.skippedPolish else { continue }
            t.skippedPolish = true
            t.stream.skipPolish()
            ids.append(id)
            emit(["event": "dictation_polish_skip", "id": id, "via": via])
        }
        if !ids.isEmpty { island.dropToasts(key: Dictation.slowToastKey) }
        return ids
    }

    /// A take's text is in (or recognition failed, or there were no words).
    private func landed(_ take: DictationTake, _ r: DictationStream.Result) {
        if !takes.values.contains(where: { $0 !== take && $0.result == nil }) { island.dropToasts(key: Dictation.slowToastKey) }
        guard !take.cancelled, takes[take.id] === take else {
            // a result nobody takes: its audio goes too (not while "Cancelled" still offers Undo for it)
            if cancelledTakes[take.id] !== take { try? FileManager.default.removeItem(at: take.wav) }
            return
        }
        if let f = r.asrError { return recognitionFailed(take, f) }
        guard !r.empty else {
            try? FileManager.default.removeItem(at: take.wav)
            if take.sendAfterPaste {         // nothing to send: Return would send something else
                emit(["event": "dictation_send", "result": "skipped", "why": "nothing_dictated", "after": "paste"])
            }
            LiveTranscript.shared.end(session: take.liveSession)
            leave(take)
            toastNothing(levels: take.levels, mic: .some(take.mic))       // the mic it listened with, and Change Mic…
            emit(["event": "dictation_text", "id": take.id, "ok": false, "asr_ms": r.timing["asr_ms"] ?? 0])
            return
        }
        take.result = r
        queue.markReady(take.id)
        pump()
    }

    /// Out of the line without a paste (a ⌥L meant for it goes too).
    private func leave(_ take: DictationTake) {
        takes[take.id] = nil
        queue.drop(take.id)
        reformatAfterPaste.forget(take.id)
        updatePhase()
        pump()
    }

    /// The next take in line, when it is its turn: pasted.
    func pump() {
        guard !inserting, let id = queue.next() else { return updatePhase() }
        guard let take = takes[id], let r = take.result else {
            queue.drop(id)
            return pump()
        }
        updatePhase()
        deliver(take, r)
    }

    /// Esc / the menu's Cancel with no take listening: the takes still on their way stop (never pasted). A paste
    /// already under way can't be taken back, but its queued Return is dropped. The stopped takes keep their audio
    /// for `undoSeconds` — "Cancelled" offers Undo (an Esc meant for the app in front, a popover, vim). Returns the
    /// ids that were stopped.
    @discardableResult
    func cancelPending() -> [String] {
        if let d = queue.delivering, let t = takes[d], t.sendAfterPaste {
            t.sendAfterPaste = false
            emit(["event": "dictation_send", "result": "cancelled", "id": d])
        }
        let ids = queue.ids.filter { $0 != queue.delivering }
        guard !ids.isEmpty else {
            if inserting { emit(["event": "dictation_cancel", "phase": "inserting", "kept": true]) }
            return []
        }
        var stopped: [String] = []
        for id in ids {
            guard let t = takes[id] else { queue.drop(id); continue }
            // still polishing (a model loading, a slow answer): Esc types what was heard instead of waiting
            // ("Still polishing… Esc types it as spoken"); the take stays in the line and lands as a fallback
            if t.stage == .polishing, t.result == nil, t.failure == nil, !t.skippedPolish {
                t.skippedPolish = true
                t.stream.skipPolish()
                emit(["event": "dictation_cancel", "id": id, "phase": "polishing", "skipped_polish": true])
                continue
            }
            t.cancelled = true
            t.sendAfterPaste = false
            t.stream.cancel()
            LiveTranscript.shared.end(session: t.liveSession)
            takes[id] = nil
            queue.drop(id)
            reformatAfterPaste.forget(id)
            cancelledTakes[id] = t
            stopped.append(id)
            emit(["event": "dictation_cancel", "id": id, "phase": t.stage.rawValue])
        }
        island.dropToasts(key: Dictation.slowToastKey)
        // after Undo's time: the audio goes
        DispatchQueue.main.asyncAfter(deadline: .now() + Dictation.undoSeconds + 1) { [weak self] in
            guard let self = self else { return }
            for id in stopped {
                guard let t = self.cancelledTakes.removeValue(forKey: id) else { continue }
                try? FileManager.default.removeItem(at: t.wav)
            }
        }
        updatePhase()
        pump()
        return stopped
    }

    /// How long "Cancelled" offers Undo — for takes stopped on their way, and for one Esc stopped while it listened.
    static let undoSeconds = 5.0

    /// "Cancelled", with Undo when takes on their way were stopped (they go on as if Esc hadn't come).
    func toastCancelled(_ stopped: [String]) {
        guard !stopped.isEmpty else { return toast("dictation.toast.cancelled", key: Dictation.cancelToastKey, seconds: 1.2) }
        island.toast(Loc.t("dictation.toast.cancelled", table: "Dictation"), key: Dictation.cancelToastKey, icon: .keyboard,
                     seconds: Dictation.undoSeconds,
                     actionTitle: Loc.t("dictation.toast.undo", table: "Dictation"), action: { [weak self] in
            guard let self = self else { return }
            for id in stopped where self.cancelledTakes[id] != nil { self.retry(id, via: "undo_cancel") }
        })
    }

    // MARK: recognition failed

    /// A history row with no text, only the take's recording, waiting for Retry: recognition failed, or the take was
    /// cancelled while it listened (`DictationHistory.cancelledReason`). Retry finds the take in `failedTakes`, else
    /// rebuilds it from this row (`historyTake`).
    func appendAwaitingRetry(id: String, started: Date, front: NSRunningApplication?, bundle: String?, duration: Double,
                             reason: String, wav: URL) {
        let b = bundle ?? front?.bundleIdentifier
        DictationHistory.shared.append(DictationEntry(id: id, time: started, app: AppNames.name(for: b, running: front), bundle: b,
                                                      duration: duration, raw: "", polished: nil, text: "", model: nil,
                                                      fellBack: false, reason: reason, insert: "none",
                                                      audio: "audio/\(wav.lastPathComponent)"))
        DictationHistoryWindow.shared.reloadIfOpen()
    }

    /// The speech model couldn't recognise the take: its audio stays, a history row says so, the island says what
    /// failed — with Retry, or Download… when there is no model.
    private func recognitionFailed(_ take: DictationTake, _ f: DictationASRFailure) {
        if take.sendAfterPaste {
            take.sendAfterPaste = false
            emit(["event": "dictation_send", "result": "skipped", "why": "asr_failed", "after": "paste"])
        }
        LiveTranscript.shared.end(session: take.liveSession)
        appendAwaitingRetry(id: take.id, started: take.started, front: take.front, bundle: take.bundle, duration: take.duration,
                            reason: "asr_failed:\(f.code)", wav: take.wav)
        take.failure = f.code
        failedTakes[take.id] = take
        // only the last few stay in memory (an older one is retried from the history)
        if failedTakes.count > 5, let old = failedTakes.values.min(by: { $0.started < $1.started }) { failedTakes[old.id] = nil }
        leave(take)
        emit(["event": "dictation_text", "id": take.id, "ok": false, "asr_error": f.code])
        guard f == .noModel, !TeamAuthStore.requiresTeam else { return toastFailed(take.id, f) }
        // what is missing, asked again (never assumed): the key-down then refuses only while it really is missing
        refreshSpeechModels { [weak self] in
            guard let self = self else { return }
            if TeamAuthStore.requiresTeam { return self.toastFailed(take.id, f) }
            if let m = self.speechModels, m.ready {
                // there now (a download finished meanwhile, a race): just Retry
                return self.toastFailed(take.id, .failed("model_missing"))
            }
            self.noSpeechModel(kept: true)
        }
    }

    /// "Recognition failed · recording kept" (or "too slow"), with Retry.
    func toastFailed(_ id: String, _ f: DictationASRFailure) {
        MenuGlyph.shared.error()          // Peep shakes its head in the menu bar: a real failure (the audio is kept)
        let line = f.line
        if let key = line.teamAccountNotice {
            let recovery: CaptureAccountAction = line == .cloudKey ? .signIn : .account
            return island.toast(Loc.t(key, table: "Dictation"), key: Dictation.failedToastKey(id), icon: .warning, seconds: 8,
                                actionTitle: T(recovery.titleKey), action: recovery.open)
        }
        // the first failure of a run says where Retry is once this line has gone (Retry Last Dictation, Home)
        var text = Loc.t(line == .cloudModel ? "dictation.toast.asr_failed" : line.key, table: "Dictation")
        if !Dictation.retryLaterSaid {
            Dictation.retryLaterSaid = true
            text += "\n" + Loc.t("dictation.toast.retry_later", table: "Dictation")
        }
        island.toast(text, key: Dictation.failedToastKey(id), icon: .warning, seconds: 8,
                     actionTitle: Loc.t("dictation.toast.retry", table: "Dictation"), action: { [weak self] in
            self?.retry(id, via: "island")
        })
    }

    /// No speech model on this Mac (or no VAD — the small file every take goes through): the island says which, and
    /// its button gets it through the app's one download manager (`getSpeechModel`); while that download runs, how far
    /// it is, with Show. `kept`: a take failed for it, and its recording was kept (Retry comes once it is in:
    /// modelArrived). The list not read (or unreadable): no size to offer — the models' page instead.
    func noSpeechModel(kept: Bool = false) {
        guard !TeamAuthStore.requiresTeam else { return }
        emit(["event": "dictation_no_model", "missing": speechModels?.missing ?? [], "kept": kept])
        MainActor.assumeIsolated {
            let dl = ModelDownloads.shared
            // one at a time (Dictation.modelToastKey): the newest says what is true now, and the model arriving replaces it
            guard let j = DictationModels.shared.dictationJob else {
                return island.toast(Loc.t("dictation.toast.no_model_plain", table: "Dictation"), key: Dictation.modelToastKey,
                                    icon: .warning, seconds: 6, actionTitle: Loc.t("dictation.toast.no_model.settings", table: "Dictation")) {
                    SpeechPane.showDictationModels()
                }
            }
            let first = DictationModels.shared.firstModelJob
            for q in [j, first].compactMap({ $0 }) where dl.queue.contains(q.id) {
                let p = dl.progress(q.id) ?? (0, q.sizeMB)
                return island.toast(Loc.t("dictation.toast.model_downloading", table: "Dictation", modelSize(p.done),
                                          modelSize(max(p.total, q.sizeMB))), key: Dictation.modelToastKey, seconds: 6,
                                    actionTitle: Loc.t("dictation.toast.model_downloading.action", table: "Dictation")) {
                    ModelDownloads.showProgress()
                }
            }
            // no model at all (macOS 13–15): the small one first, or a cloud service's key; the recommended one stays
            // in Settings
            if !kept, let f = first {
                emit(["event": "dictation_no_model_offer", "model": f.id, "size_mb": f.sizeMB])
                var t = Island.Toast(text: Loc.t("dictation.toast.no_model", table: "Dictation"),
                                     actionTitle: Loc.t("dictation.toast.no_model.action_size", table: "Dictation", modelSize(f.sizeMB)),
                                     action: { Dictation.getSpeechModel(from: "island", job: f) })
                t.secondTitle = Loc.t("dictation.toast.no_model.cloud", table: "Dictation")
                t.second = {
                    emit(["event": "dictation_no_model_cloud"])
                    AppEnvironment.settings?.show(pane: "speech/speech.services")
                }
                t.key = Dictation.modelToastKey
                t.icon = .warning
                t.seconds = 10
                return island.toast(t)
            }
            let vad = self.speechModels?.onlyVADMissing ?? (j.sizeMB == DictationModels.vadMB)
            let text = kept ? Loc.t(vad ? "dictation.toast.no_vad.kept" : "dictation.toast.no_model.kept", table: "Dictation")
                : vad ? Loc.t("dictation.toast.no_vad", table: "Dictation")
                : Loc.t("dictation.toast.no_model", table: "Dictation")
            // needs you: the attention mark, as a failed take's; the button says what it brings and how big
            island.toast(text, key: Dictation.modelToastKey, icon: .warning, seconds: 8,
                         actionTitle: Loc.t("dictation.toast.no_model.action_size", table: "Dictation", modelSize(j.sizeMB))) {
                Dictation.getSpeechModel(from: "island")
            }
        }
    }

    /// The speech tools aren't set up (`speechToolsMissing`: an offline first run): one line, and Set Up… — the
    /// assistant's models step, where one Try Again sets them up. The list is asked for again meanwhile, so the next
    /// tap works as soon as it can be read.
    func notSetUp(from source: String) {
        emit(["event": "dictation_not_set_up", "from": source])
        island.toast(Loc.t("dictation.toast.not_set_up", table: "Dictation"), key: Dictation.modelToastKey, seconds: 8,
                     actionTitle: Loc.t("dictation.toast.not_set_up.action", table: "Dictation")) {
            Onboarding.shared.show(step: 2)
        }
        refreshSpeechModels()
    }

    /// The speech model (or the VAD) is there now: the newest take that failed for lack of it gets Retry on the
    /// island — not pasted by itself minutes later into whatever has the focus.
    func modelArrived() {
        let waiting = failedTakes.values.filter { $0.failure == DictationASRFailure.noModel.code }
        guard let take = waiting.max(by: { $0.started < $1.started }) else {
            return island.dropToasts(key: Dictation.modelToastKey)      // "Download…" is moot now
        }
        emit(["event": "dictation_model_arrived", "retry": take.id])
        // in place of a "no model · Download…" still showing or waiting
        island.toast(Loc.t("dictation.toast.model_ready", table: "Dictation"), key: Dictation.modelToastKey, seconds: 8,
                     actionTitle: Loc.t("dictation.toast.retry", table: "Dictation"), action: { [weak self] in
            self?.retry(take.id, via: "model_ready")
        })
    }

    /// Retry a take whose recognition failed (the island's button, the history's): the whole recording again, then
    /// pasted like any take — into the app in front then (from the history: always copied). `copy`: only onto the
    /// clipboard, also when the take is still in memory (the menu bar's Retry Last Dictation, Home's row: by then the
    /// user may be anywhere).
    func retry(_ id: String, via: String, copy: Bool = false) {
        guard takes[id] == nil else { return }
        if TeamAuthStore.requiresTeam, TeamAuthStore.currentCredentials() == nil {
            return showTeamSignIn(key: Dictation.failedToastKey(id))
        }
        let live = copy ? nil : (failedTakes[id] ?? cancelledTakes[id])
        failedTakes[id] = nil
        cancelledTakes[id] = nil
        let take = live ?? historyTake(id)
        island.dropToasts(key: Dictation.failedToastKey(id))      // its Retry is being done
        guard let take = take, FileManager.default.fileExists(atPath: take.wav.path) else {
            emit(["event": "dictation_retry", "id": id, "result": "no_audio", "via": via])
            return toast("dictation.toast.retry_gone", key: Dictation.failedToastKey(id))
        }
        take.cancelled = false
        take.failure = nil
        take.stage = .transcribing
        takes[id] = take
        queue.add(id)
        updatePhase()
        emit(["event": "dictation_retry", "id": id, "via": via])
        take.stream.retry(structure: take.structure, onlyForLists: take.style?.style == .auto, translate: take.translate) { [weak self] r in self?.landed(take, r) }
    }

    /// The first failure of this run said where Retry is afterwards.
    static var retryLaterSaid = false

    /// A failed take from the history (after a relaunch): its audio, today's settings, no app to paste into.
    private func historyTake(_ id: String) -> DictationTake? {
        guard let e = DictationHistory.shared.load().first(where: { $0.id == id }), let a = e.audio else { return nil }
        let wav = DictationHistory.shared.resolve(a)
        var opt = DictationStream.Options()
        opt.language = Config.shared["asr.language"] as? String ?? "auto"
        opt.streaming = false
        opt.polishTimeout = Dictation.polishTimeout
        opt.structureTimeout = Dictation.structureTimeout
        opt.loadBudget = Dictation.loadBudget
        opt.vocab = DictationVocabulary.shared.payload()
        let style = DictationStyleRouter.decide(config: Dictation.styleConfig, bundle: e.bundle)
        opt.cloud = DictationCloud.payload(takeID: e.id, sourceType: "dictation", stage: "final")
        opt.polish = Dictation.polishOn && style.style.polishes && (opt.cloud != nil || polishModel != nil)
        if opt.polish { warmPolish() }
        let s = DictationStream(id: id, dir: DictationHistory.shared.audioDir, wholeWav: wav, options: opt)
        return DictationTake(id: id, front: nil, frontKey: DictationTake.historyKey, started: e.time, duration: e.duration, wav: wav,
                             context: nil, polishTried: opt.polish, keyUp: CACurrentMediaTime(), style: style, explicit: nil,
                             toggles: 0, bundle: e.bundle, liveSession: -1, stream: s, structure: opt.polish && style.style.structures)
    }

    // MARK: the paste

    private func deliver(_ take: DictationTake, _ r: DictationStream.Result) {
        let id = take.id
        // the words this dictation wrote: by polish, or (when the speech model was told the words) by the model itself
        var terms = r.terms
        if r.biased { for t in DictationVocabulary.shared.active().map(\.term) where r.text.contains(t) && !terms.contains(t) { terms.append(t) } }
        // the take's style: the structured text when Structured asked for it (the model's pass at key-up), the
        // category's variant of light (DictationStyles.swift)
        let styled = styleText(r, take: take)
        var text = styled.text
        let styleRecord = styled.record
        // the user is in another app than the one the take started in: the text goes there all the same, the way it
        // goes into any app in front (2026-10-31, the founder: people speak in A meaning to type into B), and a double
        // tap's Return follows it there (by then the user is in that app and sees what was recognised). A switch only
        // keeps per-app switches from being remembered; `app_changed` is logged. A retry from the history has no app:
        // copied.
        let fromHistory = take.frontKey == DictationTake.historyKey
        let appChanged = !fromHistory && take.frontKey != currentFrontKey
        // the app the text goes into: the one in front now when it changed (tests keep the take's: `dictation style app`)
        let app = appChanged && !DictationInsert.testMode ? DictationFrontApp.current : take.front
        // where the text goes in, read just before pasting: the field the watch then follows for the user's fixes, and
        // the text on either side of the cursor the dictation is fitted into (DictationFit: the words that repeat the
        // field go, punctuation and spacing follow the sentence). A field whose text can't be read (WeChat) gets the
        // text as it is; nothing in the field is ever changed, only what is inserted.
        let field = !fromHistory && (Dictation.learnOn || Dictation.contextOn) ? DictationField.focused() : nil
        let now = field?.read()
        let at = now?.selection.location
        var fitted: [String] = []
        if Dictation.contextOn, let f = now {
            let ns = f.text as NSString
            let loc = min(max(0, f.selection.location), ns.length)
            let len = min(max(0, f.selection.length), ns.length - loc)
            let before = String(ns.substring(to: loc).suffix(500))
            let after = String(ns.substring(from: loc + len).prefix(500))
            // the field's sentence goes on before the cursor ("I think ▮"): polish's model already lowered a capital
            // that only started a sentence (polish.py `sentence_case`, also for a reply too short to polish; v0.9
            // dogfood: "I think The new layout is fine"). Without polish the words go in as heard, except that a
            // transcript heard in lower case keeps it (keepCase)
            let cased = !styleRecord.rendered && r.translated == nil && DictationStitch.midSentence(before)
                ? DictationStitch.keepCase(input: r.raw, output: text) : text
            var fit = Dictation.fit(cased, before: before, after: after, list: styleRecord.rendered)
            if cased != text { fit.changes.append("capital") }
            if fit.changes.count > 0 {
                emit(["event": "dictation_fit", "id": id, "changes": fit.changes, "from": text.count, "to": fit.text.count])
                text = fit.text
                fitted = fit.changes
            }
        }
        let pasteAt = CACurrentMediaTime()
        // the app the take went into, for the history, reformat-last and the per-app suggestions: the take's (tests:
        // `dictation style app`), or the one in front now when the user switched — where the text really went
        let bundle = appChanged && !DictationInsert.testMode ? app?.bundleIdentifier : take.bundle ?? app?.bundleIdentifier
        var timing = r.timing
        timing["total_ms"] = Int((pasteAt - take.keyUp) * 1000)
        // the words under the island become what is typed — polished, structured — for a moment: what a double tap
        // now sends
        if !fromHistory { LiveTranscript.shared.showTyped(text, session: take.liveSession, seconds: 1.5) } else {
            LiveTranscript.shared.end(session: take.liveSession)
        }
        inserting = true
        DictationInsert.insert(text, copyOnly: fromHistory ? "from_history" : nil, field: field, before: now) { [weak self] result in
            guard let self = self else { return }
            self.queue.delivered(id)
            self.takes[id] = nil
            self.inserting = false
            var sent = false
            let sendAsked = take.sendAfterPaste
            if take.sendAfterPaste {
                take.sendAfterPaste = false
                // not pasted (a password field, Blurt in front …): Return would send without it; no field in focus: it
                // would act on whatever is (rename the file selected on the desktop, follow a link). The one line
                // below says so. Another app than the one the take started in gets Return as any app in front
                switch DictationSendPolicy.queued(pasted: result == .pasted, noField: DictationInsert.lastNoField) {
                case .press: self.pressReturn(after: "paste"); sent = true
                case .skip(let why): emit(["event": "dictation_send", "result": "skipped", "why": why, "after": "paste"])
                }
            }
            // a ⇧ / ⌘ switch stays on in the app it was made in — not when the text went into another one
            if let sw = take.switches { self.remember(sw, appChanged: appChanged) }
            // the Dictation Lab's "keep the audio of the next N dictations" (record.dictation.lab_keep_next): only the
            // audio, never the text around the cursor
            let labKeep = Dictation.labKeepNext > 0
            if labKeep { Dictation.set("lab_keep_next", Dictation.labKeepNext - 1) }
            // "Don't keep" (retention 0): no entry, so no recording either.
            // For chunked team takes, defer deleting the local wav until the full-WAV archival upload finishes.
            let keep = (Dictation.keepAudio && Dictation.retentionDays > 0) || labKeep
            let teamSignedIn = TeamAuthStore.currentCredentials() != nil
            let deferWavRemoval = teamSignedIn && r.chunked
            if !keep, !deferWavRemoval { try? FileManager.default.removeItem(at: take.wav) }
            var entry = DictationEntry(id: id, time: take.started, app: AppNames.name(for: bundle, running: app),
                                       bundle: bundle, duration: take.duration, raw: r.asrText, polished: r.polished, text: text,
                                       model: r.model, fellBack: r.fellBack, reason: r.reason,
                                       insert: result.rawValue, audio: keep ? "audio/\(take.wav.lastPathComponent)" : nil,
                                       asrModel: r.asrModel, language: r.language,
                                       termsApplied: terms, contextUsed: r.contextUsed,
                                       context: Dictation.keepAudio && r.contextUsed ? take.context?.debugText : nil,
                                       timing: timing.filter { DictationEntry.timingKeys.contains($0.key) },
                                       repaired: r.repaired.isEmpty ? nil : r.repaired, fitted: fitted.isEmpty ? nil : fitted)
            if let model = r.structureModel, let structured = r.structured, styleRecord.rendered || styleRecord.style == DictationStyle.structured.rawValue {
                entry.polished = structured
                entry.model = model
                entry.fellBack = false
                entry.reason = nil
            }
            entry.style = styleRecord
            entry.asrChunks = r.asrChunks
            entry.fellBackParts = r.fellBackParts
            entry.translate = r.translation
            entry.asrTags = r.tags.compactMap(DictationLanguageTag.init(json:))
            if keep {
                entry.pieces = r.pieces.compactMap(DictationPieceRecord.init(json:))
                entry.windows = r.windows.compactMap(DictationWindowRecord.init(json:))
            }
            if !r.voiceDropped.isEmpty { entry.voiceDropped = r.voiceDropped }
            DictationHistory.shared.append(entry, always: labKeep)
            if teamSignedIn {
                let appDisplay = AppNames.name(for: bundle, running: app) ?? ""
                var finalizePayload: [String: Any] = [
                    "take_id": id,
                    "source_type": "dictation",
                    "raw_text": r.asrText,
                    "polished_text": text,
                    "duration_ms": Int((take.duration * 1000).rounded()),
                    "app_name": appDisplay,
                    "app_bundle": bundle ?? "",
                    "timestamp": ISO8601DateFormatter().string(from: take.started),
                ]
                // the take's project as it was at the key-down; a retry from the history leaves the server's as it is
                if let pid = take.stream.opt.projectID { finalizePayload["project_id"] = pid }
                if let m = r.asrModel, !m.isEmpty { finalizePayload["asr_model"] = m }
                if let m = entry.model ?? r.model, !m.isEmpty { finalizePayload["polish_model"] = m }
                let wavURL = take.wav
                let uploadFullWav = r.chunked
                let shouldRemoveWav = !keep && deferWavRemoval
                let basePayload = finalizePayload
                Task.detached(priority: .utility) {
                    defer {
                        if shouldRemoveWav { try? FileManager.default.removeItem(at: wavURL) }
                    }
                    var payload = basePayload
                    if uploadFullWav, FileManager.default.fileExists(atPath: wavURL.path),
                       let uploaded = try? await TeamAPI.uploadFileDirect(url: wavURL, category: "asr_audio") {
                        payload["audio_file_id"] = uploaded.fileID
                    }
                    _ = try? await TeamAPI.finalizeVoiceAsset(payload: payload)
                }
            }
            Task { @MainActor in OSSStore.shared.scheduleSync() }
            if !terms.isEmpty { DispatchQueue.global(qos: .utility).async { DictationVocabulary.shared.recordHits(terms) } }
            if result == .pasted, let f = field, let loc = at { DictationWatch.shared.start(field: f, inserted: text, location: loc) }
            // reformat-last's material: the versions, and where the text went (only while it stays untouched) — the
            // app in front at paste time, also after a switch: ⌥L acts on the text where it is
            self.rememberPaste(id: id, app: app, bundle: bundle, r: r, record: styleRecord, typed: text, result: result,
                               field: result == .pasted ? field : nil, location: at)
            DictationHistoryWindow.shared.reloadIfOpen()
            // one line about how it went (DictationDeliveredLine: never two that replace each other in one frame)
            // a double tap soon after a take that was only copied holds its Return (DictationCopiedGuard)
            self.copiedAt = result == .copied ? CACurrentMediaTime() : nil
            self.keyAfterCopy = false
            let line = DictationDeliveredLine.line(result: result.rawValue, sendAsked: sendAsked && !sent,
                                                   confirmed: DictationInsert.lastPasteConfirmed,
                                                   noField: DictationInsert.lastNoField)
            switch line {
            case .copied where DictationInsert.lastCopyReason == "no_accessibility" && !AXIsProcessTrusted():
                // only copied because Accessibility is off (only Input Monitoring granted, or a grant gone stale after
                // an update): say why, with the way to fix it — else every take is "Copied" and nothing says why
                island.toast(Loc.t("dictation.toast.copied.ax", table: "Dictation"), key: Dictation.toastKey, seconds: 6,
                             actionTitle: Loc.t("dictation.toast.set_up", table: "Dictation"), action: {
                    Dictation.shared.openSetup(from: "island")
                })
            case .copied, .copiedNotSent:
                // copied (and, after a double tap, not sent: said in the same line); a plain copy is done, so it
                // carries the ok check as every done line
                if let k = line.copyKey {
                    self.toast(k, key: Dictation.toastKey, seconds: line.copySeconds, icon: line.checked ? .check : .warning)
                }
            case .notSent:
                self.sendSkipped(nil)               // nothing went in: "Not sent"
            case .held:
                island.toast(Loc.t("dictation.toast.secure_held", table: "Dictation"), key: Dictation.toastKey, seconds: 6,
                             actionTitle: Loc.t("dictation.toast.copy", table: "Dictation"), action: {
                    DictationInsert.copy(text)
                    emit(["event": "dictation_copy_held", "id": id])
                })
            case .pastedUnsure:
                // pasted into a focus Accessibility couldn't confirm as text (WeChat & co.): in case it didn't land
                island.toast(Loc.t("dictation.toast.pasted_unsure", table: "Dictation"), key: Dictation.toastKey,
                             actionTitle: Loc.t("dictation.toast.copy_again", table: "Dictation"), action: {
                    DictationInsert.copy(text)
                    emit(["event": "dictation_copy_again", "id": id])
                })
            case .noField:
                self.keepText(text, id: id)
            case .none:
                // ⇧ (or the island) asked for a list and the structuring pass fell back: say so, or it looks
                // as if ⇧ did nothing (issue #14: the reason was only in the history)
                if take.explicit?.style == .structured, r.structureReason != nil {
                    self.toast("dictation.toast.no_list", key: Dictation.toastKey, seconds: 3, icon: .warning)
                    emit(["event": "dictation_no_list", "id": id, "reason": r.structureReason ?? ""])
                }
            }
            if result == .pasted { self.afterPaste(take, entry, polishError: r.polishCloudError, category: styleRecord.category, sent: sent) }
            if let t = r.translation, t.target != nil, result == .pasted {
                self.afterTranslate(t)
                if !t.fellBack, t.source != "app" { self.checkTranslateSuggestion(bundle: bundle) }
            }
            var out: [String: Any] = ["event": "dictation_text", "id": id, "ok": true, "raw": r.raw, "text": text,
                                      "fell_back": entry.fellBack, "reason": entry.reason ?? NSNull(),
                                      "polished": entry.polished ?? NSNull(), "model": entry.model ?? NSNull(),
                                      "insert": result.rawValue, "polish_tried": take.polishTried, "asr_text": r.asrText,
                                      "terms": terms, "context_used": r.contextUsed, "asr_model": r.asrModel ?? NSNull(),
                                      "biased": r.biased, "repaired": r.repaired, "fitted": fitted,
                                      "style": styleRecord.style, "style_source": styleRecord.source,
                                      "category": styleRecord.category, "structure_reason": r.structureReason ?? NSNull(),
                                      "rendered": styleRecord.rendered, "variant": styleRecord.variant,
                                      "style_ms": styled.ms, "app_changed": appChanged, "language": r.language ?? NSNull(),
                                      "tags": r.tags, "translate": r.translation?.json ?? NSNull()]
            for (k, v) in timing { out[k] = v }
            self.lastResult = out
            emit(out)
            // ⌥L pressed while this take was on its way: it meant this take (never a later one)
            if let via = self.reformatAfterPaste.delivered(id) { self.reformatLast(via: via) }
            self.pump()
        }
    }

    // MARK: what the island says around a take

    /// The text went to a focus that isn't a text field (the desktop, a page with nothing focused): the island keeps it
    /// (its start, DictationKeptText) with Copy until it is copied, closed, or the next take starts (the take key is
    /// dropped then). Copy copies all of it.
    func keepText(_ text: String, id: String) {
        var t = Island.Toast(text: Loc.t("dictation.toast.no_field", table: "Dictation"),
                             actionTitle: Loc.t("dictation.toast.copy", table: "Dictation"), action: { [weak self] in
            DictationInsert.copy(text)
            emit(["event": "dictation_copy_kept", "id": id])
            self?.toast("dictation.toast.copied", key: Dictation.toastKey, seconds: 2.4, icon: .check)
        })
        t.quote = DictationKeptText.preview(text)
        t.secondTitle = Loc.t("dictation.toast.close", table: "Dictation")
        t.second = { emit(["event": "dictation_kept_closed", "id": id]) }
        t.seconds = .infinity
        t.key = Dictation.toastKey
        island.toast(t)
        emit(["event": "dictation_kept", "id": id, "chars": text.count])
    }

    /// A double tap's Return didn't go in: why, so the user doesn't think the message went.
    func sendSkipped(_ why: String?) {
        switch why {
        case "no_accessibility"?:
            island.toast(Loc.t("dictation.toast.not_sent.ax", table: "Dictation"), key: Dictation.toastKey, icon: .warning,
                         actionTitle: Loc.t("dictation.toast.set_up", table: "Dictation"), action: {
                Dictation.shared.openSetup(from: "island")
            })
        case "secure_input"?: toast("dictation.toast.not_sent.secure", key: Dictation.toastKey, seconds: 3, icon: .warning)
        case "not_pasted"?: toast("dictation.toast.not_sent.copied", key: Dictation.toastKey, seconds: 3, icon: .warning)
        default: toast("dictation.toast.not_sent", key: Dictation.toastKey, seconds: 2.4, icon: .warning)
        }
    }

    /// A press this mode doesn't use: how it starts. Tap mode's held press is said every time and at once, while the
    /// key is still down (the trigger reports it past `tapMax`), so the user lets go before talking into nothing; hold
    /// mode's tap once a day, after the double-tap window (it may be a double tap's first tap).
    func missedPress(_ m: DictationTrigger.Miss) {
        if m == .heldInTapMode {
            emit(["event": "dictation_miss", "miss": "\(m)", "down": trigger.armedDown])
            return toast("dictation.toast.tap_mode", Dictation.keyShort, key: "dictation.miss", seconds: 4)
        }
        let at = CACurrentMediaTime()
        DispatchQueue.main.asyncAfter(deadline: .now() + trigger.doubleTapWindow + 0.15) { [weak self] in
            guard let self = self, self.lastSendAt < at, !self.listening else { return }
            guard Dictation.onceADay("miss_hold") else { return }
            emit(["event": "dictation_miss", "miss": "\(m)"])
            self.toast("dictation.toast.hold_mode", Dictation.keyShort, key: "dictation.miss", seconds: 4)
        }
    }

    /// true once per day for `what` (app.dictation_notices: the day each was last said).
    static func onceADay(_ what: String) -> Bool {
        guard !saidToday(what) else { return false }
        var said = Config.shared["app.dictation_notices"] as? [String: Any] ?? [:]
        said[what] = today
        Config.shared.set("app.dictation_notices", said)
        return true
    }

    /// `what` was said today already (nothing is marked).
    static func saidToday(_ what: String) -> Bool {
        if DictationInsert.testMode, ProcessInfo.processInfo.environment["BLURT_TEST_NOTICES_ALWAYS"] == "1" { return false }
        return (Config.shared["app.dictation_notices"] as? [String: Any])?[what] as? String == today
    }

    private static var today: String {
        let c = Calendar.current.dateComponents([.year, .month, .day], from: Date())
        return "\(c.year ?? 0)-\(c.month ?? 0)-\(c.day ?? 0)"
    }

    /// After a take went in: a model that fell back (once a day), else one of the first takes' tips.
    private func afterPaste(_ take: DictationTake, _ entry: DictationEntry, polishError: String?, category: String, sent: Bool) {
        var tips = Config.shared["app.dictation_tips"] as? [String: Int] ?? [:]
        tips["takes", default: 0] += 1
        Config.shared.set("app.dictation_tips", tips)
        // macOS's recogniser hears one language (AppleSpeech: no detection): the language it listened in, with the
        // way to change it — first, so a take heard in the wrong language is never put down to polish (dogfood 1.1.0:
        // a Chinese take on an English Mac came out as pinyin-like English under "No polish model downloaded"). The
        // polish line waits for a later take. Once a day for each language, so a change of language is said too.
        if entry.asrModel == AppleSpeech.modelID, let code = entry.language, !code.isEmpty, Dictation.onceADay("apple_language.\(code)") {
            emit(["event": "dictation_notice", "notice": "apple_language", "language": code])
            let name = Loc.locale.localizedString(forLanguageCode: code) ?? code
            return notice("dictation.toast.apple_language", name, button: "dictation.toast.apple_language.change", icon: .languages,
                          action: { AppEnvironment.settings?.show(pane: "speech/speech.language") })
        }
        if entry.fellBack, entry.translate?.target == nil, let failure = polishError {
            let why = TranslateFailure(failure)
            if (why == .key || why == .quota), Dictation.onceADay("team_polish_\(why)") {
                let key = why == .key ? "dictation.toast.team_polish_auth" : "dictation.toast.team_polish_quota"
                let recovery: CaptureAccountAction = why == .key ? .signIn : .account
                return notice(key, button: recovery.titleKey, action: recovery.open)
            }
        }
        let chat = category == DictationAppCategory.chat.rawValue
        guard let tip = DictationTip.next(chat: chat, sendOn: Dictation.doubleTapSend, sent: sent || take.sendAfterPaste, shown: tips),
              tip != .reformat || !hk(.reformat).isEmpty else {
            return
        }
        // after the double-tap window (a send then makes the tip moot), never over a result toast
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) { [weak self] in
            guard let self = self, island.currentToast == nil, self.lastSendAt < take.keyUp, !self.listening else { return }
            var shown = Config.shared["app.dictation_tips"] as? [String: Int] ?? [:]
            shown[tip.rawValue, default: 0] += 1
            Config.shared.set("app.dictation_tips", shown)
            emit(["event": "dictation_tip", "tip": tip.rawValue])
            switch tip {
            case .send: self.toast("dictation.tip.send", Dictation.keyShort, key: Dictation.tipToastKey, seconds: 3, passive: true)
            case .list: self.toast("dictation.tip.list", key: Dictation.tipToastKey, seconds: 3, passive: true)
            case .reformat: self.toast("dictation.tip.reformat", hk(.reformat), key: Dictation.tipToastKey, seconds: 3, passive: true)
            }
        }
    }

    /// `icon`: the line's mark (every dictation line has one: the attention triangle for what was missing or refused).
    private func notice(_ key: String, _ args: CVarArg..., button: String, icon: BlurtIcon = .warning, action: @escaping () -> Void) {
        // not a reply to what the user just did: it waits behind any reply (ToastQueue's passive lines)
        let fmt = Loc.string(key, table: "Dictation")
        var t = Island.Toast(text: args.isEmpty ? fmt : String(format: fmt, locale: Loc.locale, arguments: args),
                             actionTitle: Loc.t(button, table: "Dictation"), action: action)
        t.icon = icon
        t.seconds = 6
        t.key = Dictation.noticeToastKey
        t.passive = true
        island.toast(t)
    }

    /// The user used it themselves: its tip isn't needed any more.
    func noteUsed(_ tip: DictationTip) {
        if tip == .send { lastSendAt = CACurrentMediaTime() }
        var tips = Config.shared["app.dictation_tips"] as? [String: Int] ?? [:]
        guard (tips[tip.rawValue] ?? 0) < tip.times else { return }
        tips[tip.rawValue] = tip.times
        Config.shared.set("app.dictation_tips", tips)
    }

    // MARK: models

    /// The one way dictation gets its speech model (the island's Download, the welcome line, the Dictation page's
    /// failed take, the weaker-model notice): one job in the app's one download manager (ModelDownloads) for what is
    /// missing (DictationModels.dictationJob ← DictationSpeechModels.toGet): the configured model when that one is
    /// missing, else the recommended one; only the VAD → the selected model's setup, which brings just that (0.6 MB),
    /// without changing the choice. The island then says it started, with Show; once it is in, the key works and a
    /// take that failed for it is offered again (modelArrived). Nothing known to get: the models' page.
    /// `job`: a model the island offered (the first, small one); nil: what `dictationJob` says.
    static func getSpeechModel(from source: String, job: ModelDownloadQueue.Job? = nil) {
        guard !TeamAuthStore.requiresTeam else { return }
        MainActor.assumeIsolated {
            let m = DictationModels.shared
            Task { @MainActor in
                if m.asr == nil { await m.load() }
                guard !TeamAuthStore.requiresTeam else { return }
                guard let j = job ?? m.offerJob else {
                    emit(["event": "dictation_get_model", "kind": "asr", "from": source, "model": NSNull()])
                    return SpeechPane.showDictationModels()
                }
                emit(["event": "dictation_get_model", "kind": "asr", "from": source, "model": j.id, "size_mb": j.sizeMB,
                      "choose": j.select])
                ModelDownloads.shared.download([j], via: "dictation")
                island.toast(Loc.t("dictation.toast.model_started", table: "Dictation", modelSize(j.sizeMB), Dictation.keyShort),
                             key: Dictation.modelToastKey, seconds: 5,
                             actionTitle: Loc.t("dictation.toast.model_downloading.action", table: "Dictation")) {
                    ModelDownloads.showProgress()
                }
            }
        }
    }

    /// Settings reloads the model list (it opened, a download finished): what the key-down knows follows.
    func watchModelChanges() {
        MainActor.assumeIsolated {
            let sub = DictationModels.shared.$asr.compactMap { $0 }.receive(on: DispatchQueue.main).sink { [weak self] a in
                self?.setSpeechModels(a.dictionary)
            }
            observers.append(sub)
        }
    }

    // MARK: the history

    /// The history was cleared (Settings) or entries deleted: reformat-last and the after-typing watch forget what
    /// went; the audio of a take still listening or on its way is never deleted under it.
    func watchHistoryClear() {
        DictationHistory.liveIDs = { [weak self] in
            guard let self = self else { return [] }
            return Array(self.takes.keys) + Array(self.cancelledTakes.keys) + (self.listening || self.precapturing ? [self.entryID] : [])
        }
        let o = NotificationCenter.default.addObserver(forName: DictationHistory.changed, object: nil, queue: .main) { [weak self] n in
            guard let self = self else { return }
            let gone = n.userInfo?["ids"] as? [String]       // nil: everything
            if let lp = self.lastPaste, gone?.contains(lp.id) ?? true {
                self.lastPaste = nil
                DictationWatch.shared.stop("cleared")
            }
            if let g = gone { for i in g { self.failedTakes[i] = nil } } else { self.failedTakes = [:] }
            emit(["event": "dictation_history_changed", "ids": gone ?? NSNull()])
        }
        observers.append(o)
    }

    // MARK: re-recognize (preview & apply)

    /// Re-recognizes an existing dictation's recording in preview mode (`stage = "preview"` on both ASR and polish /
    /// structure so Team Server skips archival). Never writes to `DictationHistory`, never touches the clipboard,
    /// never pastes, and never calls `finalizeVoiceAsset`. Returns a cancellation closure.
    func previewReRecognize(
        entry: DictationEntry,
        wavURL: URL,
        completion: @escaping (Result<DictationReRecognizePreview, Error>) -> Void
    ) -> (() -> Void) {
        guard FileManager.default.fileExists(atPath: wavURL.path) else {
            DispatchQueue.main.async { completion(.failure(DictationReRecognizeError.missingAudio)) }
            return {}
        }
        var opt = DictationStream.Options()
        opt.language = Config.shared["asr.language"] as? String ?? "auto"
        opt.streaming = false
        opt.rehear = false
        opt.polishTimeout = Dictation.polishTimeout
        opt.structureTimeout = Dictation.structureTimeout
        opt.loadBudget = Dictation.loadBudget
        opt.vocab = DictationVocabulary.shared.payload()
        opt.appName = entry.app
        opt.appBundle = entry.bundle
        opt.projectID = entry.projectID
        opt.stage = "preview"
        opt.cloud = DictationCloud.payload(
            takeID: entry.id,
            sourceType: "dictation",
            stage: "preview",
            appName: entry.app,
            appBundle: entry.bundle,
            projectID: entry.projectID
        )
        let wasStructured = entry.style?.style == DictationStyle.structured.rawValue || entry.style?.rendered == true
        let wasVerbatim = !wasStructured && (
            entry.style?.style == DictationStyle.verbatim.rawValue
                || (entry.polished == nil && !entry.fellBack && entry.reason != "short")
        )
        let canPolish = Dictation.polishOn && (opt.cloud != nil || polishModel != nil)
        opt.polish = !wasVerbatim && canPolish
        opt.variant = DictationAppCategory.polishVariant(bundle: entry.bundle)
        if opt.polish { warmPolish() }
        let runStructure = wasStructured && opt.polish

        let stream = DictationStream(id: entry.id, dir: DictationHistory.shared.audioDir, wholeWav: wavURL, options: opt)
        if let ctx = DictationContext.fromHistory(
            context: entry.context,
            app: AppNames.display(name: entry.app, bundle: entry.bundle) ?? entry.app
        ) {
            stream.setContext(ctx)
        }

        let cancelLock = NSLock()
        var cancelled = false
        let cancel: () -> Void = {
            cancelLock.lock()
            cancelled = true
            cancelLock.unlock()
            stream.cancel()
        }

        emit(["event": "dictation_re_recognize", "action": "preview_start", "id": entry.id,
              "polish": opt.polish, "structure": runStructure])

        stream.previewWhole(structure: runStructure) { r in
            cancelLock.lock()
            let isCancelled = cancelled
            cancelLock.unlock()
            guard !isCancelled else { return }

            if let err = r.asrError {
                emit(["event": "dictation_re_recognize", "action": "preview_failed", "id": entry.id, "code": err.code])
                completion(.failure(DictationReRecognizeError.failed(err.code)))
                return
            }
            if r.empty {
                emit(["event": "dictation_re_recognize", "action": "preview_empty", "id": entry.id])
                completion(.failure(DictationReRecognizeError.noSpeech))
                return
            }

            let category = entry.style.flatMap { DictationAppCategory(rawValue: $0.category) }
                ?? DictationAppCategory.of(bundle: entry.bundle)
            let style: DictationStyle = wasStructured ? .structured : (wasVerbatim ? .verbatim : .light)
            var text = r.text
            var polished = r.polished
            var polishModel = r.model
            var fellBack = r.fellBack
            var reason = r.reason
            var isStructured = false
            if runStructure, let s = r.structured, !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                let picked = style.pick(light: r.text, structured: s)
                text = picked.text
                isStructured = style == .structured || picked.list
                if let sm = r.structureModel {
                    polished = s
                    polishModel = sm
                    fellBack = false
                    reason = nil
                }
            }
            text = DictationStyleVariant.apply(text, category: category, structured: isStructured).text
            var terms = r.terms
            if r.biased {
                for t in DictationVocabulary.shared.active().map(\.term) where text.contains(t) && !terms.contains(t) {
                    terms.append(t)
                }
            }

            let preview = DictationReRecognizePreview(
                raw: r.raw,
                asrText: r.asrText,
                polished: polished,
                text: text,
                asrModel: r.asrModel,
                polishModel: polishModel,
                fellBack: fellBack,
                reason: reason,
                asrChunks: r.asrChunks,
                timing: r.timing.filter { DictationEntry.timingKeys.contains($0.key) },
                terms: terms,
                repaired: r.repaired,
                structured: r.structured,
                structureModel: r.structureModel
            )
            emit(["event": "dictation_re_recognize", "action": "preview_done", "id": entry.id,
                  "asr_model": preview.asrModel ?? NSNull(), "polish_model": preview.polishModel ?? NSNull(),
                  "asr_chunks": preview.asrChunks ?? NSNull()])
            completion(.success(preview))
        }
        return cancel
    }

    /// Commits a previewed re-recognition result to local `DictationHistory` (and Team Cloud when signed in).
    func applyReRecognize(entry: DictationEntry, preview: DictationReRecognizePreview) {
        let rawText = preview.asrText.isEmpty ? preview.raw : preview.asrText
        var updated = entry
        updated.raw = rawText
        updated.polished = preview.polished
        updated.text = preview.text
        updated.asrModel = preview.asrModel
        updated.model = preview.polishModel
        updated.fellBack = preview.fellBack
        updated.reason = preview.reason
        updated.fellBackParts = nil
        updated.typedFirst = nil
        updated.timing = preview.timing.isEmpty ? nil : preview.timing.filter { DictationEntry.timingKeys.contains($0.key) }
        updated.asrChunks = preview.asrChunks
        updated.termsApplied = preview.terms
        updated.repaired = preview.repaired.isEmpty ? nil : preview.repaired
        updated.corrected = nil
        updated.pieces = nil
        updated.windows = nil

        let existsLocally = !entry.fromCloud || DictationHistory.shared.load().contains(where: { $0.id == entry.id })
        if existsLocally {
            DictationHistory.shared.replace(updated)
        }

        let teamSignedIn = TeamAuthStore.currentCredentials() != nil
        if teamSignedIn {
            let takeID = entry.id
            let polishedText = preview.text
            let asrModel = preview.asrModel
            let polishModel = preview.polishModel
            let updateCloudCache = {
                MainActor.assumeIsolated {
                    TeamMemoryStore.shared.applyReRecognized(
                        takeID: takeID,
                        rawText: rawText,
                        polishedText: polishedText,
                        asrModel: asrModel,
                        polishModel: polishModel
                    )
                }
            }
            if Thread.isMainThread {
                updateCloudCache()
            } else {
                DispatchQueue.main.async { updateCloudCache() }
            }
            var payload: [String: Any] = [
                "take_id": takeID,
                "source_type": "dictation",
                "raw_text": rawText,
                "polished_text": polishedText,
                "clear_corrected": true,
            ]
            if let m = asrModel, !m.isEmpty { payload["asr_model"] = m }
            if let m = polishModel, !m.isEmpty { payload["polish_model"] = m }
            let finalizePayload = payload
            Task.detached(priority: .utility) {
                _ = try? await TeamAPI.finalizeVoiceAsset(payload: finalizePayload)
            }
        }
        DictationHistoryWindow.shared.reloadIfOpen()
        emit(["event": "dictation_re_recognize", "action": "apply", "id": entry.id,
              "asr_model": preview.asrModel ?? NSNull(), "polish_model": preview.polishModel ?? NSNull(),
              "asr_chunks": preview.asrChunks ?? NSNull()])
    }
}

/// Preview result produced by `Dictation.shared.previewReRecognize` before the user confirms replacement.
struct DictationReRecognizePreview {
    var raw: String
    var asrText: String
    var polished: String?
    var text: String
    var asrModel: String?
    var polishModel: String?
    var fellBack: Bool
    var reason: String?
    var asrChunks: Int?
    var timing: [String: Int]
    var terms: [String]
    var repaired: [String]
    var structured: String?
    var structureModel: String?
}

enum DictationReRecognizeError: Error, Equatable {
    case missingAudio
    case noSpeech
    case failed(String)
}
