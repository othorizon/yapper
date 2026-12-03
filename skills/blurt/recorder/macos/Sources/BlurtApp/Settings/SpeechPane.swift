// Settings → Speech (K9; SettingsKit rows, titles and descriptions from SettingsCatalog), built around one question:
// which model does each job, and is the recommended set on this Mac? (docs/design/system.md §3.4)
//
//   lead       "Recommended for this Mac: Qwen3-ASR 1.7B" with Compare… at its end: dictation's
//              choices side by side in a sheet (DictationCompare.swift; also the dictation pop-up's Compare Choices…).
//   On this Mac  settings rows (no glyphs). At most one recommendation, only while something recommended is missing
//              (`transcribe.py models` for recordings / live captions / voice notes, `dictation-models` + `polish.py
//              models` for dictation): one row — the models by name, one line with the size and what they are for, the
//              page's one primary Download, a ⋯ on hover for one model at a time; what each job will use is its
//              tooltip. While anything downloads it becomes that download's bar and Stop. Then All models: Manage
//              Models… opens the library.
//   Cloud services  the services the user connected with their own key (CloudServicesPane.swift, CloudStore).
//   Each job   one row per job — Recordings, Live captions, Voice notes, Dictation (or one Speech recognition row
//              while they share a model), then Polish, Translate, Copy Text from Screen —, each with its glyph, one
//              line and the model in use in its pop-up; Choose Automatically (asr.auto, and dictation's two models
//              unpinned: DictationModels.setAuto) is a check item at the speech pop-ups' foot. The text jobs also list
//              each connected service's models. Every row's line says where its content goes ("Stays on this Mac.").
//              A job whose model isn't on this Mac says "· downloading" or "None", never names it as if in use.
//   Languages  the languages you speak (chips) and the recognition language (detect, or always one).
//   Advanced   folded at the page's foot (system.md §3.4: "› Advanced", closed at rest; a search or a link landing on
//              one of its rows unfolds it): one box for this Mac — processor threads, transcriptions at a time, GPU
//              memory, lighter models on battery — with the priority footnote right under it; then, each in a small
//              box of its own and only where it means something, Cloud recognition (once a cloud recogniser has a
//              key: its model and the audio speed, in CloudSpeechSheet) and the download mirror (in mainland China, once
//              it was set by hand, after a failed download, or when a search asks for it). The cloud services' keys are
//              never here: they live in Cloud services (CloudSpeechLines for the speech-only ones).
//   library    a sheet (ModelLibrary): one 32 pt row per model that runs here, recognition or polish — what it is
//              used for, accuracy for your languages, speed, memory, size as a table; numbers measured on this Mac
//              (`transcribe.py bench`) carry the seal; Download on hover, Measure / Show in Finder / Move to Trash in
//              the row's "…" menu (and its context menu). Move to Trash asks by the model's name and size.
// Every download goes through the app's one download manager (App/ModelDownloads.swift); this page is the one place
// that offers the recommended download (Settings → Dictation links here).
// Test hooks (BLURT_TEST_COMMANDS): `settings speech/speech.models` opens the library, `settings speech/speech.threads`
// (or `settings speech/speech.advanced`) unfolds Advanced; BLURT_TEST_SPEECH_ADVANCED=1 shows it open;
// BLURT_TEST_SPEECH_HOVER=ID shows a library row as hovered, BLURT_TEST_SPEECH_TAB=polish its tab.
// Strings: Resources/*.lproj/Speech.strings (Loc table "Speech").
import AppKit
import Combine
import SwiftUI
import BlurtCore

/// Loc.t for the Speech table (Loc.t's own variadic arguments can't be forwarded).
private func S(_ key: String, _ args: CVarArg...) -> String {
    let fmt = Loc.string(key, table: "Speech")
    return args.isEmpty ? fmt : String(format: fmt, locale: Loc.locale, arguments: args)
}

// MARK: - What transcribe.py reports

struct ASRBench: Decodable, Hashable {
    var rtf: Double?
    var peakRAM: Double?
    var cpuCores: Double?
    var rates: [String: Double]?
    var at: String?
    enum CodingKeys: String, CodingKey { case rtf, at, rates = "error", peakRAM = "peak_ram_mb", cpuCores = "cpu_cores" }
}

struct ASRModel: Decodable, Identifiable, Hashable {
    var id: String
    var name: String?
    var backend: String
    var role: String
    var local: Bool
    var sizeMB: Double
    var ramMB: Double?
    /// ISO codes, or ["multi"] for Whisper-style "every language"
    var languages: [String]
    var installed: Bool
    var path: String?
    var approx: Bool?
    var package: String?
    var runsHere: Bool?
    var fits: Bool?
    var purposes: [String]?
    var keys: [String]?
    var qualityNoteKey: String?
    var rtfRef: Double?
    var errorRef: [String: Double]?
    var bench: ASRBench?
    var isDefault: Bool?

    var multilingual: Bool { languages == ["multi"] }
    var title: String { name ?? id }

    enum CodingKeys: String, CodingKey {
        case id, name, backend, role, local, languages, installed, path, approx, package, purposes, keys, bench
        case sizeMB = "size_mb", ramMB = "ram_mb", runsHere = "runs_here", fits, qualityNoteKey = "quality_note_key"
        case rtfRef = "rtf_ref", errorRef = "error_ref", isDefault = "default"
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try? c.decode(String.self, forKey: .name)
        backend = try c.decode(String.self, forKey: .backend)
        role = (try? c.decode(String.self, forKey: .role)) ?? "asr"
        local = (try? c.decode(Bool.self, forKey: .local)) ?? true
        sizeMB = (try? c.decode(Double.self, forKey: .sizeMB)) ?? 0
        ramMB = try? c.decode(Double.self, forKey: .ramMB)
        if let l = try? c.decode([String].self, forKey: .languages) { languages = l }
        else { languages = ["multi"] }
        installed = (try? c.decode(Bool.self, forKey: .installed)) ?? false
        path = try? c.decode(String.self, forKey: .path)
        approx = try? c.decode(Bool.self, forKey: .approx)
        package = try? c.decode(String.self, forKey: .package)
        runsHere = try? c.decode(Bool.self, forKey: .runsHere)
        fits = try? c.decode(Bool.self, forKey: .fits)
        purposes = try? c.decode([String].self, forKey: .purposes)
        keys = try? c.decode([String].self, forKey: .keys)
        qualityNoteKey = try? c.decode(String.self, forKey: .qualityNoteKey)
        rtfRef = try? c.decode(Double.self, forKey: .rtfRef)
        errorRef = try? c.decode([String: Double].self, forKey: .errorRef)
        bench = try? c.decode(ASRBench.self, forKey: .bench)
        isDefault = try? c.decode(Bool.self, forKey: .isDefault)
    }

    func speaks(_ lang: String) -> Bool { multilingual || languages.contains(lang) }
}

struct ASRHardware: Decodable {
    struct GPU: Decodable { var kind: String; var name: String?; var cores: Int?; var vramGB: Double?
        enum CodingKeys: String, CodingKey { case kind, name, cores, vramGB = "vram_gb" } }
    var chip: String?
    var ramGB: Double
    var perfCores: Int
    var effCores: Int
    var gpu: GPU
    var tier: String
    var onBattery: Bool?
    enum CodingKeys: String, CodingKey {
        case chip, gpu, tier, ramGB = "ram_gb", perfCores = "perf_cores", effCores = "eff_cores", onBattery = "on_battery"
    }
}

struct ASRLimits: Decodable {
    var threads: Int
    var maxConcurrent: Int
    var maxMemoryFraction: Double
    enum CodingKeys: String, CodingKey { case threads, maxConcurrent = "max_concurrent", maxMemoryFraction = "max_memory_fraction" }
}

struct ASRState: Decodable {
    var auto: Bool
    var tier: String
    var hardware: ASRHardware
    var limits: ASRLimits
    var languages: [String]
    var languagesSet: Bool?
    var selected: [String: String?]
    var recommended: [String: String]
    var localOnly: Bool?
    var models: [ASRModel]
    enum CodingKeys: String, CodingKey {
        case auto, tier, hardware, limits, languages, selected, recommended, models
        case languagesSet = "languages_set", localOnly = "local_only"
    }
}

/// The three jobs speech recognition does, in the order the pane shows them.
enum ASRPurpose: String, CaseIterable, Identifiable {
    case batch, live, note
    var id: String { rawValue }
    var title: String { S("speech.purpose.\(rawValue)") }
    var detail: String { S("speech.purpose.\(rawValue).detail") }
    var symbol: String {
        switch self {
        case .batch: return "video"
        case .live: return "captions.bubble"
        case .note: return "mic"
        }
    }
}

/// A finished or failed measurement, kept for the session (the measured numbers themselves come back through
/// `transcribe.py models` from $BLURT_HOME/asr-bench.json).
struct BenchResult { var rtf: Double?; var error: String? }

// MARK: - Model

@MainActor
final class SpeechModel: ObservableObject {
    static let shared = SpeechModel()

    @Published var state: ASRState?
    @Published var models: [ASRModel] = []
    @Published var loading = false
    @Published var error: String?
    /// why the models couldn't be read (nil: they could): the error line's action follows it
    @Published var failure: SpeechSetup.ReadFailure?
    /// the end of what the failed read printed, for Copy Error
    var errorDetail = ""
    @Published var copied = false
    @Published var installingUV = false
    @Published var benching: Set<String> = []
    @Published var bench: [String: BenchResult] = [:]                                      // model id → last run
    @Published var language = "auto"
    @Published var mirror = false
    private var sub: AnyCancellable?

    var localOnly: Bool { Config.shared["privacy.local_asr"] as? Bool ?? false }
    var auto: Bool { state?.auto ?? true }
    var languages: [String] { state?.languages ?? [] }

    init() {
        language = Config.shared["asr.language"] as? String ?? "auto"
        mirror = ModelBundle.mirror
        // downloads are the app's one manager's (App/ModelDownloads.swift): its progress shows in these rows
        sub = ModelDownloads.shared.objectWillChange.sink { [weak self] _ in self?.objectWillChange.send() }
        // uv arrived (here, the setup assistant or the launch's quiet install): the models can be read now
        uvObserver = NotificationCenter.default.addObserver(forName: UVSetup.finished, object: nil, queue: .main) { [weak self] n in
            MainActor.assumeIsolated {
                guard let self = self else { return }
                self.installingUV = false
                if n.object != nil || self.failure == .noUV { Task { await self.load() } }
            }
        }
    }
    private var uvObserver: NSObjectProtocol?

    /// Install uv from the error line: UVSetup's quiet install (nothing when a usable one is there); its
    /// notification reloads. A uv already there answers without one, so look again shortly.
    func installUV() {
        installingUV = true
        UVSetup.ensure(via: "settings")
        DispatchQueue.main.asyncAfter(deadline: .now() + 6) { [weak self] in
            guard let self = self, self.installingUV, !UVSetup.installing else { return }
            self.installingUV = false
            Task { await self.load() }
        }
    }

    /// A model's download as its bar shows it: the running one's "N of M", "Queued" while it waits; nil otherwise.
    func download(_ id: String) -> (done: Double, total: Double, text: String)? {
        let dl = ModelDownloads.shared
        if let p = dl.progress(id) {
            if dl.isUnpacking(id) { return (p.total, p.total, S("speech.download.unpacking")) }
            return (p.done, p.total, p.done == 0 ? S("speech.download.preparing") : S("speech.download.progress", mb(p.done), mb(p.total)))
        }
        if dl.isQueued(id) { return (0, model(id)?.sizeMB ?? 1, S("speech.download.queued")) }
        return nil
    }
    /// Why the model's last download stopped on an error (nil: it didn't).
    func failed(_ id: String) -> String? {
        ModelDownloads.shared.failed[id] == nil ? nil : ModelDownloads.shared.failedText(id) ?? S("speech.download.failed")
    }

    func model(_ id: String?) -> ASRModel? { id.flatMap { i in models.first { $0.id == i } } }
    func selected(_ p: ASRPurpose) -> ASRModel? { model(state?.selected[p.rawValue] ?? nil) }
    func recommended(_ p: ASRPurpose) -> ASRModel? { model(state?.recommended[p.rawValue]) }

    func load() async {
        loading = true
        defer { loading = false }
        do {
            let r = try await SkillCLI.shared.read("transcribe.py", ["models"], timeout: 180)
            guard r.ok, let s = r.decode(ASRState.self) else { failed(stderr: r.stderr.isEmpty ? r.errorText : r.stderr); return }
            // a finished download: the suggestion folds away and the jobs show their new model
            let calm = NSWorkspace.shared.accessibilityDisplayShouldReduceMotion || state == nil
            withAnimation(calm ? nil : .easeInOut(duration: 0.25)) {
                state = s
                models = s.models.filter { $0.role == "asr" }  // not the VAD every local model uses
            }
            error = nil
            failure = nil
        } catch ScriptError.timeout {
            failed(stderr: "", timedOut: true)
        } catch { failed(stderr: "\(error)") }
    }

    /// The models couldn't be read: the line says why, and offers what can help — Install uv, Try Again (offline, a
    /// network error, a timeout), or for a package that can't be built its name and Copy Error (trying again would
    /// fail the same way).
    private func failed(stderr: String, timedOut: Bool = false) {
        let f = SpeechSetup.readFailure(uv: ScriptRunner.shared.uvPath != nil, timedOut: timedOut,
                                        online: NetworkWatch.shared.isOnline, stderr: stderr)
        failure = f
        errorDetail = SpeechSetup.errorTail(stderr)
        copied = false
        switch f {
        case .noUV: error = S("speech.error.no_uv")
        case .offline: error = S("speech.error.offline")
        case .network: error = S("speech.error.network")
        case .timeout: error = S("speech.error.timeout")
        case .broken(let p?, let tool?): error = S("speech.error.build_missing", p, tool)
        case .broken(let p?, nil): error = S("speech.error.build", p)
        case .broken(nil, _): error = S("speech.error.read")
        }
        emit(["event": "speech_read_failed", "failure": "\(f)", "detail": String(errorDetail.suffix(2000))])
    }

    /// Copy Error: the end of what the failed read printed, for an issue report.
    func copyError() {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(error.map { "\($0)\n\n\(errorDetail)" } ?? errorDetail, forType: .string)
        copied = true
    }

    /// Re-pick for this Mac (auto) and reload.
    func reapply() async {
        if auto { _ = try? await SkillCLI.shared.run("transcribe.py", ["auto", "--apply"], timeout: 120) }
        await load()
    }

    func setAuto(_ on: Bool) {
        Config.shared.set("asr.auto", on)
        Task { await reapply() }
    }

    /// A hand-picked model for one purpose: automatic choice ends, the other purposes keep what they use now.
    func choose(_ m: ASRModel, for p: ASRPurpose) {
        var cur: [String: Any] = [:]
        for q in ASRPurpose.allCases { if let id = state?.selected[q.rawValue] ?? nil { cur[q.rawValue] = id } }
        cur[p.rawValue] = m.id
        Config.shared.set("asr.models", cur)
        Config.shared.set("asr.auto", false)
        Task { await load() }
    }

    /// One model for every job — recordings, live captions, voice notes and dictation (the library's Use, the
    /// Speech recognition row): automatic choice ends; polish keeps what it uses now.
    @MainActor func useEverywhere(_ x: ASRModel) {
        let d = DictationModels.shared
        d.setAuto(false)
        if let dm = d.asr?.models.first(where: { $0.id == x.id }) { d.chooseASR(dm) }
        Config.shared.set("asr.models", Dictionary(uniqueKeysWithValues: ASRPurpose.allCases.map { ($0.rawValue, x.id) }))
        Config.shared.set("asr.auto", false)
        emit(["event": "speech_model_use", "model": x.id])
        Task { await load() }
    }

    /// Back to automatic: every job, dictation's two models too.
    @MainActor func useAuto() {
        DictationModels.shared.setAuto(true)
        setAuto(true)
    }

    /// The model every job runs on now, when they all run on one (nil: they differ, or one has none yet).
    @MainActor var everywhere: ASRModel? {
        guard let a = DictationModels.shared.asr else { return nil }
        let ids = ASRPurpose.allCases.map { state?.selected[$0.rawValue] ?? nil } + [a.selected]
        guard let first = ids.first ?? nil, ids.allSatisfy({ $0 == first }) else { return nil }
        return model(first)
    }

    func setLanguages(_ l: [String]) {
        Config.shared.set("asr.languages", l.isEmpty ? nil : l)
        if language != "auto", !l.contains(language) { setLanguage("auto") }
        Task { await reapply() }
    }

    /// macOS's recogniser listens for one language: its files are asked for at once, so the next take uses it.
    func setLanguage(_ l: String) {
        language = l
        Config.shared.set("asr.language", l == "auto" ? nil : l)
        AppleSpeech.prepare(via: "settings") { _ in Dictation.shared.refreshSpeechModels() }
    }
    func setMirror(_ on: Bool) { mirror = on; Config.shared.set("asr.hf_mirror", on) }     // explicit either way: off stays off in China
    func setLimit(_ key: String, _ value: Any?) { Config.shared.set("asr.limits.\(key)", value); Task { await load() } }
    var onBattery: String { Config.shared["asr.on_battery"] as? String ?? "lighter" }
    func setOnBattery(_ lighter: Bool) { Config.shared.set("asr.on_battery", lighter ? nil : "same"); objectWillChange.send() }

    /// `transcribe.py setup --model-id ID` through the download manager (the voice-note / recording models; reapplied
    /// for this Mac once it is in).
    func startDownload(_ m: ASRModel) {
        ModelDownloads.shared.download([.init(id: m.id, kind: .note, name: m.title, sizeMB: m.sizeMB)], via: "settings")
    }

    /// Stop: the running download ends, a queued one leaves the queue (never "failed").
    func cancelDownload(_ m: ASRModel) { ModelDownloads.shared.stop(m.id) }

    /// `transcribe.py bench --model-id ID`: spoken samples in the user's languages (macOS `say`), measured here.
    func runBench(_ m: ASRModel) async {
        benching.insert(m.id)
        defer { benching.remove(m.id) }
        do {
            let r = try await SkillCLI.shared.run("transcribe.py", ["bench", "--model-id", m.id], timeout: 1200)
            let o = r.json
            bench[m.id] = BenchResult(rtf: o?["rtf"] as? Double, error: r.ok ? nil : S("speech.bench.failed"))
            emit(["event": "bench", "model": m.id, "rtf": bench[m.id]?.rtf ?? -1])
        } catch { bench[m.id] = BenchResult(rtf: nil, error: S("speech.bench.failed")) }
        await load()
    }

    /// Only our own downloads (inside ~/.blurt/models) can be removed from here — to the Trash. Models in the shared
    /// Hugging Face cache may be used by other apps.
    func canRemove(_ m: ASRModel) -> Bool {
        guard m.installed, let p = m.path else { return false }
        return URL(fileURLWithPath: p).standardizedFileURL.path.hasPrefix(BlurtPaths.home.appendingPathComponent("models").standardizedFileURL.path)
    }
    func remove(_ m: ASRModel) {
        guard canRemove(m), let p = m.path else { return }
        NSWorkspace.shared.recycle([URL(fileURLWithPath: p)]) { _, _ in Task { @MainActor in await self.reapply() } }
    }

    // MARK: numbers for the comparison

    /// Mean error rate over the user's languages this model speaks: measured here, else the reference machine's.
    func errorRate(_ m: ASRModel) -> (value: Double, measured: Bool)? {
        let langs = languages.filter { m.speaks($0) }
        if let r = m.bench?.rates {
            let v = langs.compactMap { r[$0] }
            if !v.isEmpty { return (v.reduce(0, +) / Double(v.count), true) }
        }
        if let r = m.errorRef {
            let v = langs.compactMap { r[$0] }
            if !v.isEmpty { return (v.reduce(0, +) / Double(v.count), false) }
        }
        return nil
    }
    func speed(_ m: ASRModel) -> (value: Double, measured: Bool)? {
        if let r = m.bench?.rtf, r > 0 { return (1 / r, true) }
        if let r = m.rtfRef, r > 0 { return (1 / r, false) }
        return nil
    }
    func memory(_ m: ASRModel) -> (value: Double, measured: Bool)? {
        if let p = m.bench?.peakRAM { return (p, true) }
        return m.ramMB.map { ($0, false) }
    }
    func missing(_ m: ASRModel) -> [String] { languages.filter { !m.speaks($0) } }
}

// MARK: - Formatting

private func mb(_ v: Double) -> String {
    ByteCountFormatter.string(fromByteCount: Int64(v * 1_048_576), countStyle: .memory)
}

private func percent(_ v: Double, digits: Int = 1) -> String {
    let f = NumberFormatter()
    f.locale = Loc.locale
    f.numberStyle = .percent
    f.minimumFractionDigits = 0
    f.maximumFractionDigits = digits
    return f.string(from: v as NSNumber) ?? "\(v)"
}

private func decimal(_ v: Double, digits: Int = 0) -> String {
    let f = NumberFormatter()
    f.locale = Loc.locale
    f.numberStyle = .decimal
    f.maximumFractionDigits = digits
    return f.string(from: v as NSNumber) ?? "\(v)"
}

/// Whole sentences one after another: a space between them in English, none after Chinese full stops.
private func sentences(_ parts: [String]) -> String {
    parts.filter { !$0.isEmpty }.joined(separator: Loc.isChinese ? "" : " ")
}

/// A language's name in the UI language ("Japanese" / "日语").
private func languageName(_ code: String) -> String {
    Loc.locale.localizedString(forLanguageCode: code) ?? code
}

/// A language's name in itself ("日本語"), for the list a person picks their own languages from.
func endonym(_ code: String) -> String {
    let l = Locale(identifier: code)
    let n = l.localizedString(forLanguageCode: code) ?? code
    return n.prefix(1).uppercased(with: l) + n.dropFirst()
}

/// Languages offered in the picker: the ones the bundled models have been measured on first, then the rest of what
/// the multilingual models understand.
private let offeredLanguages = ["en", "zh", "yue", "ja", "ko", "es", "fr", "de", "it", "pt", "ru", "ar", "hi", "vi", "th",
                                "id", "ms", "tr", "nl", "pl", "sv", "da", "fi", "cs", "el", "hu", "ro", "uk", "fa", "fil"]

/// The pop-ups' last items: open the library, or the comparison (dictation's), instead of choosing.
private let moreModels = "__more"
private let compareChoices = "__compare"

// MARK: - Pane

struct SpeechPane: View {
    @ObservedObject var m = SpeechModel.shared
    @ObservedObject var d = DictationModels.shared
    @ObservedObject private var auth = TeamAuthStore.shared
    /// the capabilities turned off (General's switches): a job that only they have is dimmed and says so
    @ObservedObject private var features = SettingsFeatures.shared

    /// Settings → Models at speech recognition (Settings → Dictation's "Change…").
    @MainActor static func showDictationModels() {
        AppEnvironment.settings?.show(pane: "speech/speech.recognition")
    }

    var body: some View {
        SettingsPage(.speech, lead: SettingsLead(text: Text(S("speech.team.lead")))) {
            teamSection
            jobsSection
            languagesSection
        }
        // the bottom edge as the top (the search results' fade): a row the window ends on slips under it, never cut
        .overlay(alignment: .bottom) {
            LinearGradient(colors: [SettingsMetrics.ground.opacity(0), SettingsMetrics.ground], startPoint: .top, endPoint: .bottom)
                .frame(height: SettingsMetrics.bottomFade)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
        .task { await m.load() }
        .task { await d.load() }
    }

    private var accountDetail: String {
        guard let boot = auth.bootstrap else { return S("speech.account.detail") }
        let user = boot.user.displayName.isEmpty ? boot.user.email : boot.user.displayName
        let host = URL(string: auth.serverURL)?.host ?? auth.serverURL
        return host.isEmpty ? user : "\(user) · \(host)"
    }

    private func teamModelName(_ id: String) -> String {
        guard !id.isEmpty else { return S("speech.purpose.none_yet") }
        if let name = auth.bootstrap?.models.available.first(where: { $0.id == id })?.name, !name.isEmpty {
            return name
        }
        return ModelCatalog.name(id, live: nil) ?? id
    }

    @ViewBuilder var teamSection: some View {
        SettingsGroup("speech.team") {
            SettingRow("speech.account", detail: accountDetail, icon: "person.crop.circle") {
                HStack(spacing: 8) {
                    Button(T("settings.account.manage")) {
                        AppEnvironment.settings?.show(pane: "account")
                    }
                    .buttonStyle(SettingsOutlinedButtonStyle())
                    Button(T("team.account.sign_out")) {
                        Task { await auth.signOut() }
                    }
                    .buttonStyle(SettingsOutlinedButtonStyle())
                }
            }
        }
    }

    /// Which model does each job: read-only defaults assigned by Team Server.
    @ViewBuilder var jobsSection: some View {
        let defaults = auth.bootstrap?.models.defaults ?? TeamModelDefaults()
        SettingsGroup("speech.jobs", title: S("speech.section.jobs"), footer: S("speech.team.jobs.footer")) {
            SettingRow("speech.recognition", detail: unused(.dictation, .cards, .recording), icon: "waveform") {
                ModelName(text: teamModelName(defaults.asr))
            }
            .disabled(unused(.dictation, .cards, .recording) != nil)
            SettingRow("speech.polish", detail: unused(.dictation), icon: "wand.and.stars") {
                ModelName(text: teamModelName(defaults.polish))
            }
            .disabled(unused(.dictation) != nil)
            SettingRow("speech.translate", detail: unused(.dictation, .screenText), icon: CloudJob.translate.symbol) {
                ModelName(text: teamModelName(defaults.translate))
            }
            .disabled(unused(.dictation, .screenText) != nil)
            SettingRow("speech.vision", detail: unused(.screenText), icon: CloudJob.vision.symbol) {
                ModelName(text: teamModelName(defaults.vision))
            }
            .disabled(unused(.screenText) != nil)
        }
    }

    /// "Feature is off" for a job that only capabilities turned off have (General's switches).
    func unused(_ caps: Capability...) -> String? {
        caps.allSatisfy(features.off.contains) ? T("settings.feature.off") : nil
    }

    // MARK: Languages

    @ViewBuilder var languagesSection: some View {
        SettingsGroup("speech.languages",
                      footer: S(m.state?.languagesSet == true ? "speech.languages.footer" : "speech.languages.footer.system")) {
            SettingsLine {
                HStack(alignment: .top, spacing: 0) {
                    FlowLayout(spacing: 6) {
                        ForEach(m.languages, id: \.self) { code in
                            LanguageChip(title: endonym(code), help: languageName(code), removable: m.languages.count > 1) {
                                m.setLanguages(m.languages.filter { $0 != code })
                            }
                        }
                        Menu {
                            ForEach(offeredLanguages.filter { !m.languages.contains($0) }, id: \.self) { code in
                                Button(endonym(code) + (endonym(code) == languageName(code) ? "" : " — " + languageName(code))) {
                                    m.setLanguages(m.languages + [code])
                                }
                            }
                        } label: {
                            Label(S("speech.languages.add"), systemImage: "plus")
                        }
                        .menuStyle(.borderlessButton)
                        .fixedSize()
                        .frame(height: LanguageChip.height)
                    }
                }
            }
            SettingRow("speech.language") {
                let langs = m.languages + (m.language != "auto" && !m.languages.contains(m.language) ? [m.language] : [])
                ChoicePopup(label: S("speech.advanced.language"),
                            choices: [("auto", S("speech.advanced.language.auto"))]
                                + langs.map { ($0, endonym($0)) },
                            selection: Binding(get: { m.language }, set: { m.setLanguage($0) }), dividers: [1])
            }
        }
    }
}

/// A sheet's subject by its id (`.sheet(item:)` needs an Identifiable).
struct SheetID: Identifiable { let id: String }

// MARK: - Pieces

/// A job's model: its name, quiet, one line in the control column.
private struct ModelName: View {
    var text: String
    var body: some View {
        Text(text).font(.system(size: SettingsMetrics.titleSize)).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
            .frame(maxWidth: SettingsMetrics.controlWidth, alignment: .trailing)
            .help(text)
    }
}

/// A language you speak: its name in itself, × to remove it (not the last one). Chips and the Add menu share one
/// height, so they sit on one baseline.
private struct LanguageChip: View {
    static let height: CGFloat = 22
    var title: String
    var help: String
    var removable: Bool
    var remove: () -> Void
    @State private var hover = false
    var body: some View {
        HStack(spacing: 4) {
            Text(title).font(.system(size: 12))
            if removable {
                Button(action: remove) {
                    Image(systemName: "xmark").font(.system(size: 8, weight: .bold))
                        .foregroundStyle(hover ? .primary : .secondary)
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(S("speech.languages.remove", title))
            }
        }
        .padding(.leading, 9).padding(.trailing, removable ? 6 : 9)
        .frame(height: LanguageChip.height)
        .background(Capsule().fill(Color.secondary.opacity(hover ? 0.18 : 0.11)))
        .onHover { hover = $0 }
        .help(help)
        .animation(.easeOut(duration: 0.12), value: hover)
    }
}

/// Left-to-right wrapping layout for the language chips.
private struct FlowLayout: Layout {
    var spacing: CGFloat = 6
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let width = proposal.width ?? .infinity
        var x: CGFloat = 0, y: CGFloat = 0, line: CGFloat = 0, maxX: CGFloat = 0
        for v in subviews {
            let s = v.sizeThatFits(.unspecified)
            if x > 0 && x + s.width > width { x = 0; y += line + spacing; line = 0 }
            x += s.width + spacing
            line = max(line, s.height)
            maxX = max(maxX, x - spacing)
        }
        return CGSize(width: min(maxX, width), height: y + line)
    }
    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var x = bounds.minX, y = bounds.minY, line: CGFloat = 0
        for v in subviews {
            let s = v.sizeThatFits(.unspecified)
            if x > bounds.minX && x + s.width > bounds.maxX { x = bounds.minX; y += line + spacing; line = 0 }
            v.place(at: CGPoint(x: x, y: y), proposal: ProposedViewSize(s))
            x += s.width + spacing
            line = max(line, s.height)
        }
    }
}

