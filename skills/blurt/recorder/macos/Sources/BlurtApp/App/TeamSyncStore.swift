import Foundation
import Combine
import BlurtCore

/// Coordinates bidirectional Team Cloud sync between local cache (`index.db` / `projects.json`)
/// and the Yapper Team Server (Cloud Projects, Cloud Items, OSS presigned attachments, and 2-level ACL).
///
/// Local captures and edits land immediately on disk for instant responsiveness, show a `.syncing` badge
/// (which gates Copy Instruction / Copy Full Text until cloud upload completes), and converge to `.synced`
/// once attachments are committed to OSS and the item is persisted in PostgreSQL.
@MainActor
final class TeamSyncStore: ObservableObject {
    static let shared = TeamSyncStore()
    nonisolated static let changed = Notification.Name("dev.easyagentteam.yapper.teamSync.changed")

    struct ItemRecord: Codable, Equatable, Sendable {
        var uid: String
        var syncStatus: String // "syncing" | "synced" | "failed"
        var syncError: String?
        var cloudVersion: Int?
        var ownerID: String
        var ownerName: String
        var permission: TeamPermission
        var visibility: String
        var projectShared: Bool? = nil
        var itemCode: String
        var remoteAttachments: [TeamAttachment]
        var updatedAt: String
        var dirty: Bool
        /// the item's project on the server as last synced (nil: Unassigned, or an older ledger)
        var projectID: String? = nil

        var isProjectShared: Bool { projectShared ?? false }
    }

    private struct PersistedLedger: Codable {
        var userID: String
        var items: [String: ItemRecord]
        var uploadedFiles: [String: String] // sha256 -> file_id
    }

    @Published private(set) var pulling = false
    @Published private(set) var lastPullError: String?
    @Published private(set) var members: [TeamMember] = []
    @Published private(set) var projectsByID: [String: TeamProject] = [:]
    @Published private(set) var records: [String: ItemRecord] = [:]

    private var uploadedFiles: [String: String] = [:] // sha256 -> file_id
    private var inFlightPushes: Set<String> = []
    private var pendingRepush: Set<String> = []
    private var lastPullAt: Date = .distantPast
    private var pollTimer: Timer?
    private var pullTask: Task<Void, Never>?
    private var observers: [NSObjectProtocol] = []
    private var started = false
    private var loadedUserID: String = ""

    private var ledgerURL: URL { BlurtPaths.home.appendingPathComponent("team-sync.json") }
    private var mediaCacheDir: URL { BlurtPaths.home.appendingPathComponent("cloud/media") }

    private init() {
        loadLedger()
    }

    var currentUserID: String { TeamAuthStore.shared.bootstrap?.user.id ?? loadedUserID }
    var isSignedIn: Bool { TeamAuthStore.currentCredentials() != nil }

    // MARK: Lifecycle

    func start() {
        guard !started else { return }
        started = true
        observers.append(NotificationCenter.default.addObserver(forName: TeamAuthStore.changed, object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor in self?.handleAuthChanged() }
        })
        NetworkWatch.shared.onBackOnline { [weak self] in
            Task { @MainActor in
                guard let self, self.isSignedIn else { return }
                self.retryAllFailed()
                self.pullNow()
            }
        }
        pollTimer = Timer.scheduledTimer(withTimeInterval: 20, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self, self.isSignedIn else { return }
                self.retryAllFailed()
                self.pullNow()
            }
        }
        handleAuthChanged()
    }

    private func handleAuthChanged() {
        guard let boot = TeamAuthStore.shared.bootstrap, TeamAuthStore.currentCredentials() != nil else {
            pullTask?.cancel()
            pullTask = nil
            pulling = false
            return
        }
        if loadedUserID != boot.user.id {
            loadedUserID = boot.user.id
            loadLedger()
        }
        pullNow(sweepLocal: true)
    }

    // MARK: Query Helpers for UI

    func syncState(for uid: String) -> TeamSyncState {
        guard isSignedIn else { return .synced }
        if inFlightPushes.contains(uid) { return .syncing }
        guard let rec = records[uid] else {
            // Legacy non-ULID items (e.g. "L..." migrated items) are local-only and never pushed.
            guard TeamSyncRules.isValidCloudULID(uid) else { return .synced }
            // Local item not yet tracked in ledger — treat as syncing until pushed
            return .syncing
        }
        if rec.syncStatus == "failed" { return .failed(rec.syncError ?? T("main.error.generic")) }
        if rec.dirty || rec.syncStatus == "syncing" { return .syncing }
        if rec.cloudVersion != nil { return .synced }
        return .syncing
    }

    func isSynced(_ uid: String) -> Bool {
        syncState(for: uid).isSynced
    }

    func permission(for uid: String) -> TeamPermission {
        records[uid]?.permission ?? .owner
    }

    func canEdit(item uid: String) -> Bool {
        permission(for: uid).canEdit
    }

    /// Moving a team item to another project or Unassigned takes its owner or the owner of the project it is in;
    /// other writers only edit it (docs/design/hindsight-memory.md §1.3). A local-only item is mine to move.
    func canMove(item uid: String, inProject projectID: String) -> Bool {
        guard canEdit(item: uid) else { return false }
        if permission(for: uid) == .owner { return true }
        guard projectID != "inbox" else { return false }
        return projectsByID[projectID]?.permission == .owner || ProjectStore.shared.project(id: projectID)?.isOwner == true
    }

    /// Whether a push may send the item's project (a move): I own the item, or the project it is in on the server.
    private func maySendProject(_ rec: ItemRecord?) -> Bool {
        guard let rec else { return false }
        if rec.permission == .owner { return true }
        guard let pid = rec.projectID else { return false }
        return projectsByID[pid]?.permission == .owner || ProjectStore.shared.project(id: pid)?.isOwner == true
    }

    func canManageShares(item uid: String) -> Bool {
        guard let rec = records[uid] else { return false }
        return rec.permission.canManageShares && rec.cloudVersion != nil
    }

    func isSharedWithMe(item uid: String) -> Bool {
        guard let rec = records[uid], !rec.ownerID.isEmpty, !currentUserID.isEmpty else { return false }
        return rec.ownerID != currentUserID
    }

    func isSharedByMe(item uid: String) -> Bool {
        guard let rec = records[uid], !rec.ownerID.isEmpty else { return false }
        return (currentUserID.isEmpty || rec.ownerID == currentUserID) && rec.visibility == "shared"
    }

    func isProjectShared(item uid: String) -> Bool {
        records[uid]?.isProjectShared ?? false
    }

    func setItemsProjectShared(uids: [String], shared: Bool) async throws -> [TeamItem] {
        let items = try await TeamAPI.setItemsProjectShared(itemIDs: uids, projectShared: shared)
        for it in items {
            if var rec = records[it.id] {
                rec.projectShared = it.isProjectShared
                rec.visibility = it.visibility
                rec.cloudVersion = it.version
                if let u = it.updatedAt, !u.isEmpty { rec.updatedAt = u }
                records[it.id] = rec
            }
        }
        saveLedger()
        notifyChanged()
        return items
    }

    func ownerName(for uid: String) -> String? {
        guard let name = records[uid]?.ownerName, !name.isEmpty else { return nil }
        return name
    }

    var sharedWithMeUIDs: Set<String> {
        let me = currentUserID
        guard !me.isEmpty else { return [] }
        return Set(records.values.filter { !$0.ownerID.isEmpty && $0.ownerID != me }.map(\.uid))
    }

    func projectMeta(_ id: String) -> TeamProject? { projectsByID[id] }

    func canEdit(project id: String) -> Bool {
        if id == "inbox" { return true }
        return projectsByID[id]?.permission.canEdit ?? (ProjectStore.shared.project(id: id)?.canEdit ?? true)
    }

    func canManageShares(project id: String) -> Bool {
        guard id != "inbox" else { return false }
        return projectsByID[id]?.permission.canManageShares ?? (ProjectStore.shared.project(id: id)?.isOwner ?? false)
    }

    func isSharedWithMe(project id: String) -> Bool {
        guard id != "inbox" else { return false }
        if let p = projectsByID[id] { return p.permission != .owner }
        return ProjectStore.shared.project(id: id)?.isSharedWithMe ?? false
    }

    func isSharedByMe(project id: String) -> Bool {
        guard let p = projectsByID[id] else { return false }
        return p.permission == .owner && p.visibility != ProjectVisibility.private.rawValue
    }

    var activeSyncCount: Int {
        records.values.filter {
            inFlightPushes.contains($0.uid) || ($0.syncStatus != "failed" && ($0.dirty || $0.syncStatus == "syncing"))
        }.count
    }

    var failedSyncCount: Int {
        records.values.filter { $0.syncStatus == "failed" }.count
    }

    var syncedCount: Int {
        records.values.filter { !$0.dirty && $0.syncStatus == "synced" && $0.cloudVersion != nil }.count
    }

    /// Compact state fingerprint used to bust WebHost `poll` etags when cloud sync / ACL state changes without disk edits.
    func syncStatusToken(for uids: [String]) -> String {
        guard isSignedIn else { return "" }
        let parts = uids.sorted().map { uid -> String in
            let s: String
            switch syncState(for: uid) {
            case .syncing: s = "s"
            case .failed: s = "f"
            case .synced: s = "ok"
            }
            let ro = canEdit(item: uid) ? "w" : "r"
            return "\(uid):\(s):\(ro)"
        }
        return parts.joined(separator: ",")
    }

    // MARK: Push Queue (Local -> Cloud)

    func enqueueUpload(uid: String) {
        enqueueSync(uids: [uid])
    }

    func enqueueSync(uids: [String]) {
        guard isSignedIn else { return }
        var changedAny = false
        for raw in uids {
            let uid = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !uid.isEmpty else { continue }
            if !TeamSyncRules.isValidCloudULID(uid) {
                if records[uid]?.cloudVersion == nil, records.removeValue(forKey: uid) != nil {
                    changedAny = true
                }
                continue
            }
            if let existing = records[uid], !existing.permission.canEdit {
                continue
            }
            var rec = records[uid] ?? ItemRecord(
                uid: uid,
                syncStatus: "syncing",
                syncError: nil,
                cloudVersion: nil,
                ownerID: currentUserID,
                ownerName: TeamAuthStore.shared.bootstrap?.user.displayName ?? "",
                permission: .owner,
                visibility: "private",
                itemCode: "",
                remoteAttachments: [],
                updatedAt: "",
                dirty: true
            )
            rec.syncStatus = "syncing"
            rec.syncError = nil
            rec.dirty = true
            records[uid] = rec
            changedAny = true
            if inFlightPushes.contains(uid) {
                pendingRepush.insert(uid)
            } else {
                inFlightPushes.insert(uid)
                Task { await self.runPush(uid: uid) }
            }
        }
        if changedAny {
            saveLedger()
            notifyChanged()
        }
    }

    func retry(uid: String) {
        enqueueSync(uids: [uid])
    }

    func retryAllFailed() {
        var pruned = false
        var failed: [String] = []
        for (uid, rec) in records where rec.syncStatus == "failed" {
            if TeamSyncRules.shouldDropUnsynced(uid: uid, state: nil, cloudVersion: rec.cloudVersion) {
                records.removeValue(forKey: uid)
                pruned = true
            } else {
                failed.append(uid)
            }
        }
        if pruned {
            saveLedger()
            notifyChanged()
        }
        if !failed.isEmpty { enqueueSync(uids: failed) }
    }

    /// Scans local `index.db` for any non-legacy local items that have never been synced to cloud and enqueues them.
    func enqueueUnsyncedLocalItems() {
        guard isSignedIn, let reader = try? IndexReader(url: BlurtPaths.indexDB) else { return }
        guard let uids = try? reader.uids(ItemQuery(limit: 0)) else { return }
        var toPush: [String] = []
        for uid in uids {
            if let rec = records[uid] {
                if rec.dirty || rec.syncStatus == "failed" || rec.cloudVersion == nil {
                    toPush.append(uid)
                }
            } else if TeamSyncRules.isValidCloudULID(uid) {
                toPush.append(uid)
            }
        }
        if !toPush.isEmpty {
            enqueueSync(uids: toPush)
        }
    }

    private func runPush(uid: String) async {
        defer {
            inFlightPushes.remove(uid)
            if pendingRepush.remove(uid) != nil {
                inFlightPushes.insert(uid)
                Task { await self.runPush(uid: uid) }
            }
        }
        do {
            let localObj = try await fetchLocalItemJSON(uid: uid)
            guard let item = localObj["item"] as? [String: Any] else {
                // Item no longer exists locally — drop pending entry
                records.removeValue(forKey: uid)
                saveLedger()
                notifyChanged()
                return
            }

            let state = item["state"] as? String ?? "new"
            let existing = records[uid]
            if TeamSyncRules.shouldDropUnsynced(uid: uid, state: state, cloudVersion: existing?.cloudVersion) {
                // Never synced to cloud and already discarded locally (or non-ULID legacy item) — drop without uploading.
                records.removeValue(forKey: uid)
                saveLedger()
                notifyChanged()
                return
            }

            let localAttachments = try await uploadLocalAttachments(for: item)
            let attachments = Self.mergeAttachmentsForPush(local: localAttachments, remote: existing?.remoteAttachments ?? [])
            let projectIDRaw = item["project"] as? String ?? "inbox"
            let projectID: String? = (projectIDRaw == "inbox" || projectIDRaw.isEmpty || projectsByID[projectIDRaw] == nil) ? nil : projectIDRaw
            let title = (item["title"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
            let effectiveTitle = (title?.isEmpty == false ? title! : (item["id"] as? String ?? uid))
            let kind = item["kind"] as? String ?? "note"
            let quote = item["quote"] as? String ?? ""
            let severity = item["severity"] as? String ?? ""
            let workMeta = item["work"] as? [String: Any]
            let (bodyMD, sourceMeta) = buildCloudContent(from: item)

            let syncedItem: TeamItem
            if let ver = existing?.cloudVersion {
                let patchProjectID = maySendProject(existing) ? (projectID ?? "inbox") : nil
                do {
                    syncedItem = try await TeamAPI.updateItem(
                        itemID: uid,
                        expectedVersion: ver,
                        projectID: patchProjectID,
                        kind: kind,
                        state: state,
                        title: effectiveTitle,
                        bodyMD: bodyMD,
                        quote: quote,
                        severity: severity,
                        attachments: attachments,
                        workMeta: workMeta,
                        sourceMeta: sourceMeta
                    )
                } catch let apiErr as TeamAPIError where apiErr.status == 404 {
                    if state == "discarded" {
                        records.removeValue(forKey: uid)
                        saveLedger()
                        notifyChanged()
                        return
                    }
                    syncedItem = try await TeamAPI.createItem(
                        id: uid,
                        projectID: projectID,
                        title: effectiveTitle,
                        kind: kind,
                        state: state,
                        bodyMD: bodyMD,
                        quote: quote,
                        severity: severity,
                        attachments: attachments,
                        sourceMeta: sourceMeta
                    )
                } catch let apiErr as TeamAPIError where apiErr.status == 409 {
                    let latest = try await TeamAPI.getItem(itemID: uid)
                    syncedItem = try await TeamAPI.updateItem(
                        itemID: uid,
                        expectedVersion: latest.version,
                        projectID: patchProjectID,
                        kind: kind,
                        state: state,
                        title: effectiveTitle,
                        bodyMD: bodyMD,
                        quote: quote,
                        severity: severity,
                        attachments: attachments,
                        workMeta: workMeta,
                        sourceMeta: sourceMeta
                    )
                }
            } else {
                syncedItem = try await TeamAPI.createItem(
                    id: uid,
                    projectID: projectID,
                    title: effectiveTitle,
                    kind: kind,
                    state: state,
                    bodyMD: bodyMD,
                    quote: quote,
                    severity: severity,
                    attachments: attachments,
                    sourceMeta: sourceMeta
                )
            }

            let stillPending = pendingRepush.contains(uid)
            records[uid] = ItemRecord(
                uid: uid,
                syncStatus: stillPending ? "syncing" : "synced",
                syncError: nil,
                cloudVersion: syncedItem.version,
                ownerID: syncedItem.ownerID,
                ownerName: syncedItem.ownerName ?? "",
                permission: syncedItem.permission,
                visibility: syncedItem.visibility,
                projectShared: syncedItem.isProjectShared,
                itemCode: syncedItem.itemCode,
                remoteAttachments: syncedItem.attachments ?? [],
                updatedAt: syncedItem.updatedAt ?? "",
                dirty: stillPending,
                projectID: syncedItem.projectID
            )
            saveLedger()
            notifyChanged()
        } catch {
            NSLog("yapper team sync push %@ failed: %@", uid, error.localizedDescription)
            AppLogFile.error("team-sync", "push \(uid) failed: \(error.localizedDescription)")
            var rec = records[uid] ?? ItemRecord(
                uid: uid,
                syncStatus: "failed",
                syncError: error.localizedDescription,
                cloudVersion: nil,
                ownerID: currentUserID,
                ownerName: TeamAuthStore.shared.bootstrap?.user.displayName ?? "",
                permission: .owner,
                visibility: "private",
                itemCode: "",
                remoteAttachments: [],
                updatedAt: "",
                dirty: true
            )
            rec.syncStatus = "failed"
            rec.syncError = error.localizedDescription
            rec.dirty = true
            records[uid] = rec
            saveLedger()
            notifyChanged()
        }
    }

    private func fetchLocalItemJSON(uid: String) async throws -> [String: Any] {
        switch await Scripts.awaiting({ Scripts.call("items.py", ["get", uid], timeout: 30, done: $0) }) {
        case .success(let obj): return obj
        case .failure(let f) where f.code == "not_found" || f.code == "merged": return [:]
        case .failure(let f): throw f
        }
    }

    private func uploadLocalAttachments(for item: [String: Any]) async throws -> [TeamAttachment] {
        var result: [TeamAttachment] = []
        var seenFileIDs = Set<String>()

        func uploadFileID(_ url: URL, category: String) async throws -> String? {
            guard FileManager.default.fileExists(atPath: url.path) else { return nil }
            let sha = try TeamAPI.sha256Hex(of: url)
            if let cached = uploadedFiles[sha], !cached.isEmpty {
                return cached
            }
            let uploaded = try await TeamAPI.uploadFileDirect(url: url, category: category)
            uploadedFiles[sha] = uploaded.fileID
            return uploaded.fileID
        }

        func uploadOne(_ url: URL, category: String, kind: String, caption: String? = nil, timeSec: Double? = nil,
                       text: String? = nil, note: String? = nil, voiceFileID: String? = nil) async throws {
            guard let fid = try await uploadFileID(url, category: category) else { return }
            guard !seenFileIDs.contains(fid) else { return }
            seenFileIDs.insert(fid)
            result.append(TeamAttachment(fileID: fid, kind: kind, filename: url.lastPathComponent,
                                         caption: caption, timeSec: timeSec,
                                         text: text, note: note, voiceFileID: voiceFileID))
        }

        if let frames = item["frames"] as? [[String: Any]] {
            for f in frames {
                guard let path = f["path"] as? String, !path.isEmpty else { continue }
                let u = URL(fileURLWithPath: path)
                let cap = f["caption"] as? String
                let t = (f["t"] as? NSNumber)?.doubleValue
                let text = (f["text"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
                let note = (f["note"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
                var voiceFID: String? = nil
                if let voicePath = f["voice"] as? String, !voicePath.isEmpty {
                    voiceFID = try await uploadFileID(URL(fileURLWithPath: voicePath), category: "voice_memo")
                }
                try await uploadOne(u, category: "screenshot", kind: "frame", caption: cap, timeSec: t,
                                    text: (text?.isEmpty == false) ? text : nil,
                                    note: (note?.isEmpty == false) ? note : nil,
                                    voiceFileID: voiceFID)
            }
        }
        if let clipPath = item["clip"] as? String, !clipPath.isEmpty {
            let u = URL(fileURLWithPath: clipPath)
            let startSec = ((item["time"] as? [String: Any])?["start"] as? NSNumber)?.doubleValue
            try await uploadOne(u, category: "item_media", kind: "clip", timeSec: startSec)
        }
        if let src = item["source"] as? [String: Any], let voicePath = src["voice"] as? String, !voicePath.isEmpty {
            let u = URL(fileURLWithPath: voicePath)
            try await uploadOne(u, category: "voice_memo", kind: "voice")
        }
        if let atts = item["attachments"] as? [String] {
            for p in atts where !p.isEmpty {
                let u = URL(fileURLWithPath: p)
                let ext = u.pathExtension.lowercased()
                let cat = ["wav", "m4a", "mp3", "ogg", "opus"].contains(ext) ? "voice_memo"
                    : ["png", "jpg", "jpeg", "webp", "heic"].contains(ext) ? "screenshot"
                    : ["mp4", "mov", "webm", "mkv"].contains(ext) ? "recording" : "item_media"
                // User-attached audio files stay kind="file" so Cloud Handoff distinguishes them
                // from the item's own transcribed voice recording (source.voice, kind="voice").
                try await uploadOne(u, category: cat, kind: "file")
            }
        }
        return result
    }

    /// Preserve remote non-preview (`voice`/`file`) attachments that are not mirrored to local disk on pull
    /// so collaborator or multi-device PATCH updates never wipe them on the server.
    static func mergeAttachmentsForPush(local: [TeamAttachment], remote: [TeamAttachment]) -> [TeamAttachment] {
        var merged = local
        var seen = Set(local.map(\.fileID))
        for att in remote {
            let k = (att.kind ?? "").lowercased()
            if k == "frame" || k == "clip" { continue }
            if !seen.contains(att.fileID) {
                seen.insert(att.fileID)
                merged.append(att)
            }
        }
        return merged
    }

    private func buildCloudContent(from item: [String: Any]) -> (bodyMD: String, sourceMeta: [String: Any]) {
        let fieldKeys = ["summary", "why", "inspired_by", "actual", "expected", "steps", "details",
                         "done_when", "next_steps", "open_questions", "answer", "code_refs", "module"]
        var fields: [String: Any] = [:]
        var bodyParts: [String] = []
        for k in fieldKeys {
            guard let v = item[k] else { continue }
            if let s = v as? String, !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                fields[k] = s
                bodyParts.append(s)
            } else if let arr = v as? [Any], !arr.isEmpty {
                fields[k] = arr
                bodyParts.append(arr.map { "- \($0)" }.joined(separator: "\n"))
            }
        }
        var meta: [String: Any] = [:]
        if let src = item["source"] as? [String: Any] {
            if let st = src["type"] as? String {
                meta["source_type"] = st
            }
            if let sp = src["split"] as? Bool {
                meta["split"] = sp
            }
            if let sess = src["session"] as? String, !sess.isEmpty {
                let sessURL = URL(fileURLWithPath: sess)
                meta["session_id"] = sessURL.lastPathComponent
                if let vfid = Self.archivedVideoFileID(for: sessURL) {
                    meta["source_video_file_id"] = vfid
                }
            }
        }
        if let t = item["time"] as? [String: Any], let start = (t["start"] as? NSNumber)?.doubleValue {
            var timeDict: [String: Any] = ["start": start]
            if let end = (t["end"] as? NSNumber)?.doubleValue { timeDict["end"] = end }
            meta["time"] = timeDict
        }
        if !fields.isEmpty { meta["fields"] = fields }
        return (bodyParts.joined(separator: "\n\n"), meta)
    }

    static func archivedVideoFileID(for sessionURL: URL) -> String? {
        let stateURL = BlurtPaths.home.appendingPathComponent("oss-state.json")
        guard let data = try? Data(contentsOf: stateURL),
              let raw = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return nil }
        let videoPath = sessionURL.appendingPathComponent("recording.mp4").resolvingSymlinksInPath().path
        let suffix = "/sessions/\(sessionURL.lastPathComponent)/recording.mp4"
        var tables: [[String: Any]] = []
        if let f = raw["files"] as? [String: Any] { tables.append(f) }
        if let others = raw["other_targets"] as? [String: Any] {
            for v in others.values { if let t = v as? [String: Any] { tables.append(t) } }
        }
        for table in tables {
            if let direct = table[videoPath] as? [String: Any], let fid = direct["file_id"] as? String, !fid.isEmpty {
                return fid
            }
            for (k, v) in table {
                guard let entry = v as? [String: Any], let fid = entry["file_id"] as? String, !fid.isEmpty else { continue }
                let logical = entry["logical"] as? String ?? ""
                if k == videoPath || k.hasSuffix(suffix) || logical.hasSuffix(suffix) {
                    return fid
                }
            }
        }
        return nil
    }

    /// Re-syncs owner recording items after OSS archival finishes so `source_video_file_id` is backfilled.
    func backfillArchivedVideoMetadata() {
        guard isSignedIn else { return }
        let ownerUIDs = records.values.filter { $0.permission == .owner && $0.syncStatus == "synced" }.map(\.uid)
        guard !ownerUIDs.isEmpty else { return }
        enqueueSync(uids: ownerUIDs)
    }

    // MARK: Pull Engine (Cloud -> Local Mirror)

    func pullNow(sweepLocal: Bool = false) {
        guard isSignedIn else { return }
        if pullTask != nil { return }
        pulling = true
        pullTask = Task { [weak self] in
            guard let self else { return }
            defer {
                self.pulling = false
                self.pullTask = nil
            }
            do {
                try await self.pullProjectsInternal()
                try await self.pullItemsInternal()
                if self.members.isEmpty {
                    self.members = (try? await TeamAPI.listMembers()) ?? []
                }
                self.lastPullError = nil
                self.lastPullAt = Date()
                if sweepLocal {
                    self.enqueueUnsyncedLocalItems()
                }
            } catch is CancellationError {
                return
            } catch {
                NSLog("yapper team sync pull failed: %@", error.localizedDescription)
                AppLogFile.error("team-sync", "pull failed: \(error.localizedDescription)")
                self.lastPullError = error.localizedDescription
            }
            self.notifyChanged()
        }
    }

    func pullIfStale(minInterval: TimeInterval = 5) {
        guard isSignedIn, Date().timeIntervalSince(lastPullAt) >= minInterval else { return }
        pullNow()
    }

    func pullAndWait() async {
        guard isSignedIn else { return }
        if let existing = pullTask {
            await existing.value
            return
        }
        pullNow()
        if let task = pullTask {
            await task.value
        }
    }

    func refreshMembers() async {
        guard isSignedIn else { return }
        if let m = try? await TeamAPI.listMembers() {
            members = m
        }
    }

    func pullProjectsNow() async throws {
        try await pullProjectsInternal()
        notifyChanged()
    }

    private func pullProjectsInternal() async throws {
        let remote = try await TeamAPI.listProjects()
        var byID: [String: TeamProject] = [:]
        var payload: [[String: Any]] = []
        for p in remote {
            byID[p.id] = p
            payload.append([
                "id": p.id,
                "name": p.name,
                "key": p.key,
                "description": p.description,
                "permission": p.permission.rawValue,
                "visibility": p.visibility,
                "daily_report_enabled": p.dailyReportEnabled,
                "overview_enabled": p.overviewEnabled,
                "owner_id": p.ownerID,
                "owner_name": p.ownerName ?? "",
            ])
        }
        projectsByID = byID
        let before = await MainActor.run { ProjectStore.shared.currentID }
        try await ProjectStore.shared.syncCloud(payload, prune: true)
        await MainActor.run { ProjectRouting.shared.afterSync(before: before) }
    }

    private func pullItemsInternal() async throws {
        let remoteItems = try await TeamAPI.listItems(scope: "all", includeDiscarded: true, limit: 500)
        let remoteIDs = Set(remoteItems.map(\.id))

        var mirrorPayload: [[String: Any]] = []
        var updatedRecords = records

        for it in remoteItems {
            // Do not overwrite locally dirty or actively uploading items
            if inFlightPushes.contains(it.id) || records[it.id]?.dirty == true {
                continue
            }

            let prev = records[it.id]
            let needsMirror = prev == nil
                || prev?.cloudVersion != it.version
                || prev?.visibility != it.visibility
                || prev?.isProjectShared != it.isProjectShared
                || prev?.permission != it.permission
                || prev?.syncStatus != "synced"
                || !localItemExists(uid: it.id)

            if needsMirror {
                let localFrames = await downloadFramePreviews(for: it)
                var obj: [String: Any] = [
                    "uid": it.id,
                    "item_code": it.itemCode,
                    "project_id": it.projectID ?? "inbox",
                    "kind": it.kind,
                    "state": it.state,
                    "title": it.title,
                    "body_md": it.bodyMD,
                    "quote": it.quote,
                    "severity": it.severity,
                    "owner_id": it.ownerID,
                    "owner_name": it.ownerName ?? "",
                    "permission": it.permission.rawValue,
                    "visibility": it.visibility,
                    "project_shared": it.isProjectShared,
                    "version": it.version,
                    "created_at": it.createdAt ?? "",
                    "updated_at": it.updatedAt ?? "",
                ]
                if let wm = it.workMeta { obj["work_meta"] = wm.mapValues(\.anyValue) }
                if let sm = it.sourceMeta { obj["source_meta"] = sm.mapValues(\.anyValue) }
                if !localFrames.isEmpty { obj["local_frames"] = localFrames }
                if let localClip = await downloadClipPreview(for: it) { obj["local_clip"] = localClip }
                mirrorPayload.append(obj)
            }

            updatedRecords[it.id] = ItemRecord(
                uid: it.id,
                syncStatus: "synced",
                syncError: nil,
                cloudVersion: it.version,
                ownerID: it.ownerID,
                ownerName: it.ownerName ?? "",
                permission: it.permission,
                visibility: it.visibility,
                projectShared: it.isProjectShared,
                itemCode: it.itemCode,
                remoteAttachments: it.attachments ?? [],
                updatedAt: it.updatedAt ?? "",
                dirty: false,
                projectID: it.projectID
            )
        }

        // Prune previously-synced items that were deleted or unshared on the server
        var pruneUIDs: [String] = []
        for (uid, rec) in records {
            if rec.cloudVersion != nil && !rec.dirty && !inFlightPushes.contains(uid) && !remoteIDs.contains(uid) {
                pruneUIDs.append(uid)
                updatedRecords.removeValue(forKey: uid)
            }
        }

        if !mirrorPayload.isEmpty || !pruneUIDs.isEmpty {
            let stdinData = try JSONSerialization.data(withJSONObject: [
                "items": mirrorPayload,
                "prune_uids": pruneUIDs,
            ])
            _ = await Scripts.awaiting {
                Scripts.call("items.py", ["cloud-mirror", "--stdin"], stdin: stdinData, timeout: 60, done: $0)
            }
        }

        records = updatedRecords
        saveLedger()
    }

    private func localItemExists(uid: String) -> Bool {
        guard let reader = try? IndexReader(url: BlurtPaths.indexDB) else { return false }
        return ((try? reader.item(uid: uid)) ?? nil) != nil
    }

    private func downloadFramePreviews(for item: TeamItem) async -> [[String: Any]] {
        guard let atts = item.attachments, !atts.isEmpty else { return [] }
        var out: [[String: Any]] = []
        for att in atts {
            let ext = URL(fileURLWithPath: att.filename ?? "").pathExtension.lowercased()
            let isImage = att.kind == "frame" || ["png", "jpg", "jpeg", "webp", "heic"].contains(ext)
            guard isImage, !att.fileID.isEmpty else { continue }
            let suffix = ext.isEmpty ? "png" : ext
            let dest = mediaCacheDir.appendingPathComponent("\(att.fileID).\(suffix)")
            if !FileManager.default.fileExists(atPath: dest.path) {
                do {
                    _ = try await TeamAPI.downloadFile(fileID: att.fileID, to: dest)
                } catch {
                    AppLogFile.error("team-sync", "download frame \(att.fileID) failed: \(error.localizedDescription)")
                }
            }
            if FileManager.default.fileExists(atPath: dest.path) {
                var frame: [String: Any] = ["path": dest.path]
                if let cap = att.caption, !cap.isEmpty { frame["caption"] = cap }
                if let t = att.timeSec, t > 0 { frame["t"] = t }
                if let text = att.text, !text.isEmpty { frame["text"] = text }
                if let note = att.note, !note.isEmpty { frame["note"] = note }
                if let vfid = att.voiceFileID, !vfid.isEmpty {
                    let vdest = mediaCacheDir.appendingPathComponent("\(vfid).wav")
                    if !FileManager.default.fileExists(atPath: vdest.path) {
                        do {
                            _ = try await TeamAPI.downloadFile(fileID: vfid, to: vdest)
                        } catch {
                            AppLogFile.error("team-sync", "download frame voice \(vfid) failed: \(error.localizedDescription)")
                        }
                    }
                    if FileManager.default.fileExists(atPath: vdest.path) {
                        frame["voice"] = vdest.path
                    }
                }
                out.append(frame)
            }
        }
        return out
    }

    private func downloadClipPreview(for item: TeamItem) async -> String? {
        guard let atts = item.attachments, !atts.isEmpty else { return nil }
        for att in atts where att.kind == "clip" && !att.fileID.isEmpty {
            let ext = URL(fileURLWithPath: att.filename ?? "").pathExtension.lowercased()
            let suffix = ext.isEmpty ? "mp4" : ext
            let dest = mediaCacheDir.appendingPathComponent("\(att.fileID).\(suffix)")
            if !FileManager.default.fileExists(atPath: dest.path) {
                _ = try? await TeamAPI.downloadFile(fileID: att.fileID, to: dest)
            }
            if FileManager.default.fileExists(atPath: dest.path) {
                return dest.path
            }
        }
        return nil
    }

    // MARK: Cloud Project CRUD

    func createProject(name: String, key: String = "", description: String = "",
                       visibility: ProjectVisibility = .private) async throws -> TeamProject {
        let p = try await TeamAPI.createProject(name: name, key: key, description: description, visibility: visibility)
        try await pullProjectsNow()
        return p
    }

    /// Changes who can see a cloud project; refreshes the project list once it changed.
    func setProjectVisibility(id: String, to visibility: ProjectVisibility, confirm: Bool = false) async throws -> TeamVisibilityChange {
        let result = try await TeamAPI.setProjectVisibility(projectID: id, visibility: visibility, confirm: confirm)
        if result == .changed { try await pullProjectsNow() }
        return result
    }

    func visibility(of projectID: String) -> ProjectVisibility? {
        let raw = projectsByID[projectID]?.visibility ?? ProjectStore.shared.project(id: projectID)?.visibility
        return raw.flatMap(ProjectVisibility.init(rawValue:))
    }

    /// Turns a cloud project's daily report on or off (owner only); refreshes the project list.
    func setProjectDailyReport(id: String, enabled: Bool) async throws {
        _ = try await TeamAPI.setProjectDailyReport(projectID: id, enabled: enabled)
        try await pullProjectsNow()
    }

    func dailyReportEnabled(of projectID: String) -> Bool {
        projectsByID[projectID]?.dailyReportEnabled ?? false
    }

    /// Turns a cloud project's standing overview on or off (owner only); refreshes the project list.
    func setProjectOverview(id: String, enabled: Bool) async throws {
        _ = try await TeamAPI.setProjectOverview(projectID: id, enabled: enabled)
        try await pullProjectsNow()
    }

    func overviewEnabled(of projectID: String) -> Bool {
        projectsByID[projectID]?.overviewEnabled ?? false
    }

    func renameProject(id: String, to name: String) async throws {
        _ = try await TeamAPI.updateProject(projectID: id, name: name)
        try await pullProjectsNow()
    }

    func updateProject(id: String, name: String?, description: String?) async throws {
        _ = try await TeamAPI.updateProject(projectID: id, name: name, description: description)
        try await pullProjectsNow()
    }

    /// Triggers an immediate full sync (projects + items), waiting for any in-flight pull to finish first.
    func syncNow() async {
        guard isSignedIn else { return }
        if let existing = pullTask {
            await existing.value
        }
        pullNow()
        if let task = pullTask {
            await task.value
        }
    }

    func deleteProject(id: String) async throws {
        try await TeamAPI.deleteProject(projectID: id)
        // Migrate unsynced/dirty local items in the deleted project to inbox before pruning projects.json
        // and cleaning up the old local project mirror folder.
        var dirtyUIDs: [String] = []
        if let reader = try? IndexReader(url: BlurtPaths.indexDB),
           let localUIDs = try? reader.uids(ItemQuery(project: id, limit: 0)) {
            dirtyUIDs = localUIDs.filter { uid in
                guard let rec = records[uid] else { return true }
                return inFlightPushes.contains(uid) || rec.dirty || rec.cloudVersion == nil
            }
        }
        if !dirtyUIDs.isEmpty {
            _ = await Scripts.awaiting { Scripts.move(dirtyUIDs, to: "inbox", done: $0) }
            enqueueSync(uids: dirtyUIDs)
        }
        await syncNow()
        if projectsByID[id] == nil {
            let mirrorDir = BlurtPaths.home.appendingPathComponent("cloud/projects").appendingPathComponent(id)
            if FileManager.default.fileExists(atPath: mirrorDir.path) {
                try? FileManager.default.removeItem(at: mirrorDir)
            }
        }
        notifyChanged()
    }

    // MARK: Cloud Organize (Cards & Recordings -> Cloud Items)

    func organizeCards(shots: [Shot], projectID: String?) async throws -> [String] {
        var cardsPayload: [[String: Any]] = []
        for s in shots {
            var card: [String: Any] = [
                "type": s.kind == .voice ? "voice" : "shot",
                "text": s.text ?? "",
                "said": s.said ?? "",
                "kind": s.itemKind?.rawValue ?? "",
            ]
            if let t = s.t { card["t"] = t }
            if let marked = s.markedURL, FileManager.default.fileExists(atPath: marked.path) {
                let up = try await TeamAPI.uploadFileDirect(url: marked, category: "screenshot")
                card["marked_file_id"] = up.fileID
                card["file_id"] = up.fileID
            } else if let best = s.bestURL, FileManager.default.fileExists(atPath: best.path) {
                let up = try await TeamAPI.uploadFileDirect(url: best, category: "screenshot")
                card["file_id"] = up.fileID
            } else if let wav = s.voiceURL, FileManager.default.fileExists(atPath: wav.path) {
                let up = try await TeamAPI.uploadFileDirect(url: wav, category: "voice_memo")
                card["file_id"] = up.fileID
            }
            cardsPayload.append(card)
        }
        var payload: [String: Any] = [
            "job_type": "cards",
            "language": Loc.isChinese ? "zh" : "en",
            "cards": cardsPayload,
        ]
        if let pid = projectID, !pid.isEmpty, pid != "inbox" { payload["project_id"] = pid }
        let sub = try await TeamAPI.submitOrganizeJob(payload: payload)
        guard let jobObj = sub["job"] as? [String: Any], let jobID = jobObj["id"] as? String else {
            throw TeamAPIError.http(status: 500, code: "organize_failed", message: "Missing organize job id")
        }
        return try await pollOrganizeJob(jobID: jobID)
    }

    private func pollOrganizeJob(jobID: String) async throws -> [String] {
        for _ in 0..<90 {
            try await Task.sleep(nanoseconds: 1_500_000_000)
            let res = try await TeamAPI.getOrganizeJob(jobID: jobID)
            guard let job = res["job"] as? [String: Any], let st = job["status"] as? String else { continue }
            if st == "done" {
                await pullAndWait()
                return job["result_item_ids"] as? [String] ?? []
            }
            if st == "failed" {
                let msg = job["error_message"] as? String ?? "Cloud organize failed"
                throw TeamAPIError.http(status: 500, code: "organize_failed", message: msg)
            }
        }
        throw TeamAPIError.http(status: 504, code: "timeout", message: "Cloud organize timed out")
    }

    // MARK: Persistence

    private func loadLedger() {
        guard let data = try? Data(contentsOf: ledgerURL),
              let ledger = try? JSONDecoder().decode(PersistedLedger.self, from: data) else {
            records = [:]
            uploadedFiles = [:]
            return
        }
        if !loadedUserID.isEmpty && !ledger.userID.isEmpty && ledger.userID != loadedUserID {
            records = [:]
            uploadedFiles = [:]
            return
        }
        if loadedUserID.isEmpty { loadedUserID = ledger.userID }
        let beforeCount = ledger.items.count
        records = ledger.items.filter { !TeamSyncRules.shouldDropUnsynced(uid: $0.key, state: nil, cloudVersion: $0.value.cloudVersion) }
        uploadedFiles = ledger.uploadedFiles
        if records.count != beforeCount {
            saveLedger()
        }
    }

    private func saveLedger() {
        let ledger = PersistedLedger(userID: currentUserID, items: records, uploadedFiles: uploadedFiles)
        guard let data = try? JSONEncoder().encode(ledger) else { return }
        try? FileManager.default.createDirectory(at: ledgerURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        let tmp = ledgerURL.appendingPathExtension("tmp")
        if (try? data.write(to: tmp, options: .atomic)) != nil {
            _ = try? FileManager.default.replaceItemAt(ledgerURL, withItemAt: tmp)
        }
    }

    private func notifyChanged() {
        NotificationCenter.default.post(name: Self.changed, object: nil)
    }
}
