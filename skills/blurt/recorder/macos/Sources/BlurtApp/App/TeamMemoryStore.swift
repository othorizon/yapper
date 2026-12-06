// TeamMemoryStore: multi-device dictation history (with tombstone propagation & idempotent cloud delete),
// and the signed-in member’s vocabulary.
import Foundation
import BlurtCore

@MainActor
public final class TeamMemoryStore: ObservableObject {
    public static let shared = TeamMemoryStore()
    public static let vocabSynced = Notification.Name("dev.easyagentteam.yapper.team.vocab_synced")

    public enum DeleteOutcome: Equatable {
        case ok
        case offline(String)
        case timeout(String)
    }

    @Published public var cloudAssets: [TeamVoiceAsset]
    @Published public var isSyncingHistory = false
    @Published public var isSyncingVocab = false

    nonisolated private static var dictationDir: URL {
        BlurtPaths.home.appendingPathComponent("dictation", isDirectory: true)
    }

    private static var cloudHistoryURL: URL {
        dictationDir.appendingPathComponent("cloud_history.json")
    }

    private init() {
        self.cloudAssets = Self.loadCloudAssetsFromDisk()
    }

    private static func loadCloudAssetsFromDisk() -> [TeamVoiceAsset] {
        guard let data = try? Data(contentsOf: cloudHistoryURL),
              let decoded = try? JSONDecoder().decode([TeamVoiceAsset].self, from: data) else {
            return []
        }
        return decoded
    }

    private static func saveCloudAssetsToDisk(_ assets: [TeamVoiceAsset]) {
        guard let data = try? JSONEncoder().encode(assets) else { return }
        try? FileManager.default.createDirectory(at: dictationDir, withIntermediateDirectories: true)
        try? data.write(to: cloudHistoryURL, options: .atomic)
    }

    public var isSignedIn: Bool {
        TeamAuthStore.currentCredentials() != nil
    }

    // MARK: - Cloud dictation history sync & delete

    public func syncCloudHistory() async {
        guard isSignedIn, !isSyncingHistory else { return }
        isSyncingHistory = true
        defer { isSyncingHistory = false }
        do {
            var all: [TeamVoiceAsset] = []
            var page = 1
            while page <= 5 {
                let res = try await TeamAPI.listVoiceAssets(sourceType: "dictation", includeDeleted: true, page: page, pageSize: 100)
                all.append(contentsOf: res.assets)
                if all.count >= res.total || res.assets.count < 100 { break }
                page += 1
            }
            // Propagate cloud tombstones to local history without triggering cloud delete.
            let deletedIDs = Set(all.filter(\.isDeleted).map(\.takeID)).filter { !$0.isEmpty }
            if !deletedIDs.isEmpty {
                let local = DictationHistory.shared.load()
                let toDrop = local.filter { deletedIDs.contains($0.id) }.map(\.id)
                if !toDrop.isEmpty {
                    DictationHistory.shared.delete(toDrop)
                }
            }
            cloudAssets = all
            Self.saveCloudAssetsToDisk(all)
            DictationHistoryWindow.shared.reloadIfOpen()
        } catch {
            // Keep cached cloud assets if offline.
        }
    }

    /// Moves one of my dictations into a project, or to Unassigned (nil), and keeps the cached cloud row in step so the
    /// history shows where it went at once. Throws what the server said (403: no write access to that project).
    public func moveDictation(takeID: String, projectID: String?) async throws {
        let asset = try await TeamAPI.moveVoiceAsset(takeID: takeID, projectID: projectID)
        if let asset {
            if let i = cloudAssets.firstIndex(where: { $0.takeID == takeID }) {
                cloudAssets[i] = asset
            } else {
                cloudAssets.append(asset)
            }
            Self.saveCloudAssetsToDisk(cloudAssets)
        }
        DictationHistoryWindow.shared.reloadIfOpen()
    }

    /// Updates the cached cloud row after a local re-recognition replacement so `mergeCloudAssets` immediately reflects
    /// the new text/models and does not re-overlay a stale `correctedText` before the server finalize finishes.
    public func applyReRecognized(takeID: String, rawText: String, polishedText: String, asrModel: String?, polishModel: String?) {
        guard let i = cloudAssets.firstIndex(where: { $0.takeID == takeID }) else { return }
        var a = cloudAssets[i]
        a.rawText = rawText
        a.polishedText = polishedText
        a.correctedText = nil
        if let m = asrModel, !m.isEmpty { a.asrModel = m }
        a.polishModel = polishModel ?? ""
        cloudAssets[i] = a
        Self.saveCloudAssetsToDisk(cloudAssets)
    }

    /// Commits a delayed delete after the 5-second Undo window naturally expires.
    /// Does NOT delete local files until the server confirms deletion.
    public func commitDelete(ids: [String]) async -> DeleteOutcome {
        guard !ids.isEmpty else { return .ok }
        guard isSignedIn else { return .ok }
        do {
            if ids.count == 1, let first = ids.first {
                try await TeamAPI.deleteVoiceAsset(takeID: first)
            } else {
                try await TeamAPI.batchDeleteVoiceAssets(takeIDs: ids)
            }
            let gone = Set(ids)
            cloudAssets.removeAll { gone.contains($0.takeID) }
            Self.saveCloudAssetsToDisk(cloudAssets)
            return .ok
        } catch let apiErr as TeamAPIError {
            if apiErr.status == 404 {
                let gone = Set(ids)
                cloudAssets.removeAll { gone.contains($0.takeID) }
                Self.saveCloudAssetsToDisk(cloudAssets)
                return .ok
            }
            return .timeout(apiErr.localizedDescription)
        } catch let urlErr as URLError {
            switch urlErr.code {
            case .notConnectedToInternet, .networkConnectionLost, .cannotFindHost,
                 .cannotConnectToHost, .dnsLookupFailed, .dataNotAllowed:
                return .offline(urlErr.localizedDescription)
            default:
                return .timeout(urlErr.localizedDescription)
            }
        } catch {
            return .timeout(error.localizedDescription)
        }
    }

    // MARK: - Cloud vocabulary

    private var vocabRequested = false

    public func syncVocab() async {
        guard isSignedIn else { return }
        vocabRequested = true
        guard !isSyncingVocab else { return }
        isSyncingVocab = true
        defer { isSyncingVocab = false }
        let store = DictationVocabulary.shared
        let marker = store.url.deletingLastPathComponent().appendingPathComponent("vocabulary-imported")
        while vocabRequested {
            vocabRequested = false
            let auth = TeamAuthStore.shared
            guard let user = auth.bootstrap?.user.id else { return }
            let account = auth.serverURL + "/" + user
            let edits = store.pendingEdits()
            do {
                if !FileManager.default.fileExists(atPath: marker.path) {
                    let legacy = try store.legacyPayload()
                    if !legacy.isEmpty { _ = try await TeamAPI.vocabulary(userID: user, terms: legacy, importing: true) }
                    guard auth.bootstrap?.user.id == user, auth.serverURL + "/" + user == account else { continue }
                    try FileManager.default.createDirectory(at: marker.deletingLastPathComponent(), withIntermediateDirectories: true)
                    try Data(account.utf8).write(to: marker, options: .atomic)
                }
                let response = try await TeamAPI.vocabulary(userID: user, terms: store.editPayload(edits))
                store.receiveCloud(response.terms, acknowledged: edits, account: account)
                NotificationCenter.default.post(name: Self.vocabSynced, object: nil)
            } catch {
                AppLogFile.error("vocab", error.localizedDescription)
                if !edits.isEmpty, auth.bootstrap?.user.id == user, auth.serverURL + "/" + user == account {
                    store.rejectCloudEdits(edits, account: account)
                    if (error as? TeamAPIError)?.status == 409 { vocabRequested = true }
                    NotificationCenter.default.post(name: Self.vocabSynced, object: nil)
                    island.toast(error.localizedDescription, actionTitle: nil, action: nil)
                }
            }
        }
    }
}
