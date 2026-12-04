// TeamMemoryStore: local cache and cloud sync for Hindsight memory privacy preferences,
// multi-device dictation history (with tombstone propagation & idempotent cloud delete),
// and two-tier conflict-free vocabulary sync.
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

    @Published public var prefs: TeamMemoryPrefs
    @Published public var cloudAssets: [TeamVoiceAsset]
    @Published public var isSyncingHistory = false
    @Published public var isSyncingPrefs = false
    @Published public var isSyncingVocab = false

    private static let lock = NSLock()
    private static var cachedPrefs: TeamMemoryPrefs = TeamMemoryStore.loadPrefsFromDisk()

    private static var dictationDir: URL {
        BlurtPaths.home.appendingPathComponent("dictation", isDirectory: true)
    }

    private static var prefsURL: URL {
        dictationDir.appendingPathComponent("memory_prefs.json")
    }

    private static var cloudHistoryURL: URL {
        dictationDir.appendingPathComponent("cloud_history.json")
    }

    private init() {
        self.prefs = Self.currentPrefsSnapshot()
        self.cloudAssets = Self.loadCloudAssetsFromDisk()
    }

    // MARK: - Non-isolated synchronous privacy evaluation (safe on dictation background queues)

    nonisolated public static func currentPrefsSnapshot() -> TeamMemoryPrefs {
        lock.lock()
        defer { lock.unlock() }
        return cachedPrefs
    }

    nonisolated public static func evaluateDictation(bundle: String?, appName: String?) -> (eligible: Bool, reason: String?) {
        currentPrefsSnapshot().evaluateDictation(bundle: bundle, appName: appName)
    }

    nonisolated private static func loadPrefsFromDisk() -> TeamMemoryPrefs {
        guard let data = try? Data(contentsOf: prefsURL),
              let decoded = try? JSONDecoder().decode(TeamMemoryPrefs.self, from: data) else {
            return TeamMemoryPrefs()
        }
        return decoded
    }

    nonisolated private static func savePrefsToDisk(_ prefs: TeamMemoryPrefs) {
        lock.lock()
        cachedPrefs = prefs
        lock.unlock()
        guard let data = try? JSONEncoder().encode(prefs) else { return }
        try? FileManager.default.createDirectory(at: dictationDir, withIntermediateDirectories: true)
        try? data.write(to: prefsURL, options: .atomic)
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

    // MARK: - Privacy preferences

    public func refreshPrefs() async {
        guard isSignedIn else { return }
        isSyncingPrefs = true
        defer { isSyncingPrefs = false }
        do {
            let remote = try await TeamAPI.getMemoryPrefs()
            prefs = remote
            Self.savePrefsToDisk(remote)
        } catch {
            // Keep cached preferences on offline/transient failures.
        }
    }

    @discardableResult
    public func updatePrefs(shareDictationToTeam: Bool, excludedApps: [TeamExcludedApp]) async -> Bool {
        let next = TeamMemoryPrefs(shareDictationToTeam: shareDictationToTeam, excludedApps: excludedApps, updatedAt: prefs.updatedAt)
        prefs = next
        Self.savePrefsToDisk(next)
        guard isSignedIn else { return true }
        isSyncingPrefs = true
        defer { isSyncingPrefs = false }
        do {
            let saved = try await TeamAPI.updateMemoryPrefs(shareDictationToTeam: shareDictationToTeam, excludedApps: excludedApps)
            prefs = saved
            Self.savePrefsToDisk(saved)
            return true
        } catch {
            return false
        }
    }

    @discardableResult
    public func excludeApp(id: String, name: String) async -> Bool {
        let trimmedID = id.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedName = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let key = trimmedID.isEmpty ? trimmedName : trimmedID
        guard !key.isEmpty else { return false }
        let display = trimmedName.isEmpty ? key : trimmedName
        if prefs.excludedApps.contains(where: { $0.id.caseInsensitiveCompare(key) == .orderedSame }) {
            return true
        }
        var apps = prefs.excludedApps
        apps.append(TeamExcludedApp(id: key, name: display))
        return await updatePrefs(shareDictationToTeam: prefs.shareDictationToTeam, excludedApps: apps)
    }

    @discardableResult
    public func removeExcludedApp(id: String) async -> Bool {
        let apps = prefs.excludedApps.filter { $0.id.caseInsensitiveCompare(id) != .orderedSame }
        return await updatePrefs(shareDictationToTeam: prefs.shareDictationToTeam, excludedApps: apps)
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

    @discardableResult
    public func setTeamVisibility(takeID: String, eligible: Bool) async -> Bool {
        guard isSignedIn else { return false }
        do {
            let updated = try await TeamAPI.setVoiceAssetTeamVisibility(takeID: takeID, teamEligible: eligible)
            if let idx = cloudAssets.firstIndex(where: { $0.takeID == takeID }) {
                cloudAssets[idx] = updated
            } else {
                cloudAssets.insert(updated, at: 0)
            }
            Self.saveCloudAssetsToDisk(cloudAssets)
            DictationHistoryWindow.shared.reloadIfOpen()
            return true
        } catch {
            return false
        }
    }

    // MARK: - Two-tier vocabulary sync

    public func syncVocab() async {
        guard isSignedIn, !isSyncingVocab else { return }
        isSyncingVocab = true
        defer { isSyncingVocab = false }
        do {
            let payload = DictationVocabulary.shared.payloadForCloudSync()
            let resp = try await TeamAPI.syncVocab(terms: payload)
            let changed = DictationVocabulary.shared.mergeCloudSync(
                serverTerms: resp.terms,
                serverOverrides: resp.overrides
            )
            if changed {
                NotificationCenter.default.post(name: Self.vocabSynced, object: nil)
            }
        } catch {
            // Silent retry on next window focus / edit.
        }
    }
}
