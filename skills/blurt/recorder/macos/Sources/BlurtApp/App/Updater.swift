// Auto-update with Sparkle 2 (release builds only: YAPPER_SPARKLE=1, see Package.swift). The contract is
// docs/design/updates.md. Feed: the team server this Mac is signed in to (feedURLString(for:) → UpdateFeed.appcastURL:
// /api/v1/releases/appcast.xml?channel=<Info.plist YapperUpdateChannel>&arch=<this process>), never a static
// SUFeedURL. Every feed request carries `Authorization: Bearer <access token>`; the update download never does (its
// URL carries a ticket, and the server redirects it to OSS, which refuses a request signed twice). Updates are
// EdDSA-signed and the key in SUPublicEDKey verifies them. Without a valid key (a local build) the updater stays off,
// so a build that can't verify updates never offers one.
// Signed out, or with no server, nothing is checked: the menu items grey out, and a scheduled check that came due
// meanwhile runs once the session is back.
// Checks are on from the first launch (Info.plist SUEnableAutomaticChecks: no "check automatically?" question), once a
// day. A menu-bar app is always "in the background" to Sparkle, so a scheduled check that finds an update leaves the
// reminder to us (gentle reminders): the island says which version is there, with Update…, and the menu-bar menu's
// row reads "Update to X…" until the update window has been seen. An update that downloaded on its own (the user
// ticked Sparkle's "automatically download and install") says so too, with Restart Now — never a silent swap.
import AppKit
import BlurtCore
#if canImport(Sparkle)
import Sparkle
#endif

final class Updater: NSObject {
    static let shared = Updater()

    /// Base64 of a 32-byte Ed25519 public key
    static var publicKeyIsValid: Bool {
        guard let k = Bundle.main.object(forInfoDictionaryKey: "SUPublicEDKey") as? String, let d = Data(base64Encoded: k) else { return false }
        return d.count == 32
    }

    /// stable or dev, fixed when the app was built (scripts/macos-release/build.sh --channel)
    static var channel: String { UpdateFeed.channel(Bundle.main.object(forInfoDictionaryKey: "YapperUpdateChannel")) }

    /// The appcast of the team server this Mac is signed in to; nil while signed out or without a server.
    static var feedURL: String? {
        guard let creds = TeamAuthStore.currentCredentials() else { return nil }
        return UpdateFeed.appcastURL(server: creds.serverURL, channel: channel, arch: UpdateFeed.processArch)
    }

    /// The version a background check found that the user hasn't looked at yet (the menu row names it); nil: none.
    private(set) var pending: String?
    static let toastKey = "update"

    #if canImport(Sparkle)
    private var controller: SPUStandardUpdaterController?
    private var authObserver: NSObjectProtocol?
    /// A scheduled check came due while signed out (or with an expiring token): it runs once a fresh session is there.
    private var deferredCheck = false

    /// The menu-bar app calls this once at launch.
    func start() {
        guard controller == nil, Updater.publicKeyIsValid else { return }
        controller = SPUStandardUpdaterController(startingUpdater: true, updaterDelegate: self, userDriverDelegate: self)
        authObserver = NotificationCenter.default.addObserver(forName: TeamAuthStore.changed, object: nil, queue: .main) { [weak self] _ in
            self?.sessionChanged()
        }
    }

    var available: Bool { controller != nil }
    var canCheck: Bool { Updater.feedURL != nil && (controller?.updater.canCheckForUpdates ?? false) }

    @objc func checkForUpdates(_ sender: Any?) {
        guard controller != nil, Updater.feedURL != nil else { return }
        activateApp()
        withFreshToken { [weak self] in self?.controller?.checkForUpdates(sender) }
    }

    /// Fetch and evaluate the feed without any UI (tests): the result arrives as an "update_probe" event on stdout.
    func probe() { withFreshToken { [weak self] in self?.controller?.updater.checkForUpdateInformation() } }

    /// Background check that downloads (and EdDSA-verifies) an update silently; it installs when the app quits (tests).
    func silentUpdate() {
        withFreshToken { [weak self] in
            guard let u = self?.controller?.updater else { return }
            u.automaticallyChecksForUpdates = true
            u.automaticallyDownloadsUpdates = true
            u.checkForUpdatesInBackground()
        }
    }

    /// Runs `check` once the access token has a few minutes left (refreshed if it hadn't), and only while signed in.
    private func withFreshToken(_ check: @escaping () -> Void) {
        Task { @MainActor in
            _ = try? await TeamAuthStore.shared.ensureFreshCredentials()
            guard Updater.feedURL != nil else { return }
            check()
        }
    }

    /// Signed in again (or the token was refreshed): a scheduled check held back meanwhile runs now. Signed out: no
    /// reminder of an update this Mac can no longer fetch.
    private func sessionChanged() {
        guard Updater.feedURL != nil else {
            pending = nil
            controller?.updater.httpHeaders = nil
            return
        }
        guard deferredCheck, let u = controller?.updater, u.automaticallyChecksForUpdates, !u.sessionInProgress else { return }
        deferredCheck = false
        emit(["event": "update_check_resumed"])
        u.checkForUpdatesInBackground()
    }
    #else
    func start() {}
    var available: Bool { false }
    var canCheck: Bool { false }
    @objc func checkForUpdates(_ sender: Any?) {}
    func probe() {}
    func silentUpdate() {}
    #endif
}

#if canImport(Sparkle)
extension Updater: SPUUpdaterDelegate {
    func feedURLString(for updater: SPUUpdater) -> String? { Updater.feedURL }

    /// Before every check (scheduled, from the menu, or a probe) and before Sparkle reads `httpHeaders` for the feed
    /// request (SPUUpdater.m checkForUpdatesWithDriver:…: this delegate call, then `checkForUpdatesAtAppcastURL:…
    /// httpHeaders:_httpHeaders`). Throwing skips the check; for a scheduled one Sparkle keeps the daily schedule.
    func updater(_ updater: SPUUpdater, mayPerform updateCheck: SPUUpdateCheck) throws {
        let refuse = { (reason: String) -> NSError in
            emit(["event": "update_check_skipped", "reason": reason, "check": updateCheck.rawValue])
            return NSError(domain: "dev.easyagentteam.yapper.updates", code: 1,
                           userInfo: [NSLocalizedDescriptionKey: T("team.login.sign_in_required")])
        }
        guard let creds = TeamAuthStore.currentCredentials(), Updater.feedURL != nil else {
            updater.httpHeaders = nil
            if updateCheck == .updatesInBackground { deferredCheck = true }
            throw refuse("signed_out")
        }
        // The menu and the test hooks refresh first (withFreshToken); a scheduled check can't wait for the network
        // here, so with under a minute left it refreshes and runs again (sessionChanged).
        if creds.expiresAt.timeIntervalSinceNow < 60 {
            if updateCheck == .updatesInBackground {
                deferredCheck = true
                Task { @MainActor in _ = try? await TeamAuthStore.shared.ensureFreshCredentials() }
                throw refuse("token_expiring")
            }
        }
        updater.httpHeaders = UpdateFeed.feedHeaders(accessToken: creds.accessToken)
    }

    /// The download is authorized by the ticket in its URL; the Bearer header must not follow it to OSS
    /// (SPUCoreBasedUpdateDriver.m downloadUpdateFromAppcastItem:…: the request built from `httpHeaders` is handed
    /// to this delegate call, then downloaded as it is).
    func updater(_ updater: SPUUpdater, willDownloadUpdate item: SUAppcastItem, with request: NSMutableURLRequest) {
        for key in (request.allHTTPHeaderFields ?? [:]).keys where key.caseInsensitiveCompare("Authorization") == .orderedSame {
            request.setValue(nil, forHTTPHeaderField: key)
        }
        emit(["event": "update_download", "version": item.versionString, "host": request.url?.host ?? "",
              "authorization": request.value(forHTTPHeaderField: "Authorization") != nil])
    }

    func updater(_ updater: SPUUpdater, didFindValidUpdate item: SUAppcastItem) {
        emit(["event": "update_probe", "found": true, "version": item.versionString, "short": item.displayVersionString])
    }
    func updaterDidNotFindUpdate(_ updater: SPUUpdater, error: Error) {
        emit(["event": "update_probe", "found": false, "reason": (error as NSError).localizedDescription])
    }
    func updater(_ updater: SPUUpdater, willInstallUpdateOnQuit item: SUAppcastItem, immediateInstallationBlock: @escaping () -> Void) -> Bool {
        emit(["event": "update_ready", "version": item.versionString])
        // downloaded on its own: said, with Restart Now; otherwise it installs when Blurt quits
        var t = Island.Toast(text: T("app.update.ready", item.displayVersionString), actionTitle: T("app.update.ready.action"),
                             action: { immediateInstallationBlock() })
        t.key = Updater.toastKey
        t.seconds = 15
        island.toast(t)
        return true
    }
    func updater(_ updater: SPUUpdater, didAbortWithError error: Error) {
        emit(["event": "update_error", "error": (error as NSError).localizedDescription])
    }
}

extension Updater: NSMenuItemValidation {
    /// The main menu's Check for Updates… (About and Help) greys out while a check is already running, and while signed out.
    func validateMenuItem(_ menuItem: NSMenuItem) -> Bool {
        menuItem.action == #selector(checkForUpdates(_:)) ? canCheck : true
    }
}

extension Updater: SPUStandardUserDriverDelegate {
    // A menu-bar app (LSUIElement) has no Dock icon to badge: Sparkle shows its update window when it finds one
    // in the background, and we bring ourselves forward for it.
    var supportsGentleScheduledUpdateReminders: Bool { true }

    func standardUserDriverWillHandleShowingUpdate(_ handleShowingUpdate: Bool, forUpdate update: SUAppcastItem, state: SPUUserUpdateState) {
        if handleShowingUpdate { return activateApp() }
        // a scheduled check found it while we are "in the background": our own reminder
        pending = update.displayVersionString
        emit(["event": "update_reminder", "version": update.displayVersionString, "user_initiated": state.userInitiated])
        var t = Island.Toast(text: T("app.update.found", update.displayVersionString), actionTitle: T("app.update.found.action"),
                             action: { [weak self] in self?.checkForUpdates(nil) })
        t.key = Updater.toastKey
        t.seconds = 15
        island.toast(t)
    }

    func standardUserDriverDidReceiveUserAttention(forUpdate update: SUAppcastItem) { pending = nil }
    func standardUserDriverWillFinishUpdateSession() { pending = nil }
}
#endif
