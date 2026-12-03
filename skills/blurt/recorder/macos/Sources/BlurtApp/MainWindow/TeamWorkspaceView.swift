import AppKit
import SwiftUI
import BlurtCore

/// Compact centered login gate displayed in MainWindowController before Team sign-in.
struct TeamLoginGateHost: View {
    var body: some View {
        TeamLoginView()
            .frame(width: 392)
            .background(Color(nsColor: .windowBackgroundColor).ignoresSafeArea())
    }
}

/// Sidebar full page hosting the Team Workspace view inside MainWindowController.
final class TeamFullPage: FullPage {
    let viewController: NSViewController

    @MainActor
    init() {
        let vc = NSHostingController(rootView: TeamWorkspaceView())
        vc.sizingOptions = []
        self.viewController = vc
    }
}

/// Pure Team Cloud sign-in sheet (EAT Portal OIDC + optional dev login).
struct TeamLoginView: View {
    @ObservedObject var auth = TeamAuthStore.shared
    @State private var serverInput: String = TeamAuthStore.shared.serverURL
    @State private var errorText: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 12) {
                if let icon = NSApp.applicationIconImage {
                    Image(nsImage: icon)
                        .resizable()
                        .frame(width: 44, height: 44)
                        .accessibilityHidden(true)
                }
                VStack(alignment: .leading, spacing: 2) {
                    Text("Yapper").font(.title2.bold())
                    Text(T("team.slogan")).font(.subheadline).foregroundStyle(.secondary)
                }
            }
            VStack(alignment: .leading, spacing: 4) {
                Text(T("team.login.title")).font(.headline)
                Text(T("team.login.subtitle"))
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if auth.restoring {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(T("team.login.restoring")).font(.callout).foregroundStyle(.secondary)
                }
                .padding(.vertical, 8)
            } else {
                TextField(T("team.server_url"), text: $serverInput)
                    .textFieldStyle(.roundedBorder)
                    .disabled(auth.signingIn)

                if let err = errorText ?? auth.lastError {
                    Text(err)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .fixedSize(horizontal: false, vertical: true)
                }

                HStack(spacing: 8) {
                    Button {
                        Task {
                            errorText = nil
                            do {
                                try await auth.signInWithOIDC(serverURL: serverInput)
                            } catch is CancellationError {
                                errorText = nil
                            } catch {
                                errorText = error.localizedDescription
                            }
                        }
                    } label: {
                        Text(auth.signingIn ? T("team.login.waiting") : T("team.login.oidc_button"))
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(auth.signingIn || serverInput.trimmingCharacters(in: .whitespaces).isEmpty)

                    if auth.signingIn {
                        Button(T("action.cancel")) {
                            errorText = nil
                            auth.cancelSignIn()
                        }
                    }
                }
            }

            Text(T("team.archival.notice"))
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 24)
        .padding(.top, 16)
        .padding(.bottom, 22)
        .frame(maxWidth: 392, alignment: .leading)
        .onAppear {
            if serverInput.isEmpty && !auth.serverURL.isEmpty {
                serverInput = auth.serverURL
            }
        }
    }
}

/// Native macOS SwiftUI workspace for Cloud Projects, Collaborative Items (2-level ACL), Quotas, and MCP Tokens.
struct TeamWorkspaceView: View {
    @ObservedObject var auth = TeamAuthStore.shared
    @ObservedObject var oss = OSSStore.shared

    @State private var scope = "all"
    @State private var projects: [TeamProject] = []
    @State private var selectedProjectID: String = ""
    @State private var items: [TeamItem] = []
    @State private var members: [TeamMember] = []
    @State private var newItemTitle = ""
    @State private var newProjectName = ""
    @State private var sharingItem: TeamItem?
    @State private var mcpTokens: [TeamMCPToken] = []
    @State private var freshMCPToken: String?

    var body: some View {
        if let boot = auth.bootstrap {
            VStack(spacing: 12) {
                HStack {
                    Text(boot.user.displayName.isEmpty ? boot.user.email : boot.user.displayName)
                        .font(.headline)
                    Spacer()
                    Picker("", selection: $scope) {
                        Text(T("team.scope.all")).tag("all")
                        Text(T("team.scope.mine")).tag("mine")
                        Text(T("team.scope.shared")).tag("shared")
                    }
                    .pickerStyle(.segmented)
                    .frame(width: 240)
                    Button(T("team.storage.sync_now")) { oss.syncNow() }
                        .disabled(oss.syncing)
                    Button(T("team.account.sign_out")) {
                        Task { await auth.signOut() }
                    }
                }
                .padding(.horizontal)

                HStack(alignment: .top, spacing: 16) {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(T("team.projects.title")).font(.subheadline.bold())
                        List(selection: $selectedProjectID) {
                            Text(T("team.projects.all")).tag("")
                            Text(T("team.projects.inbox")).tag("inbox")
                            ForEach(projects) { p in
                                HStack {
                                    Text("\(p.key) \(p.name)")
                                    Spacer()
                                    if p.permission != .owner {
                                        Text(p.permission == .write ? T("team.perm.write") : T("team.perm.read"))
                                            .font(.caption)
                                            .foregroundStyle(.secondary)
                                    }
                                }.tag(p.id)
                            }
                        }
                        HStack {
                            TextField(T("team.projects.new_placeholder"), text: $newProjectName)
                            Button(T("team.action.add")) {
                                let name = newProjectName.trimmingCharacters(in: .whitespaces)
                                guard !name.isEmpty else { return }
                                newProjectName = ""
                                Task {
                                    _ = try? await TeamAPI.createProject(name: name)
                                    await reload()
                                }
                            }
                        }
                    }
                    .frame(width: 240)

                    VStack(alignment: .leading, spacing: 8) {
                        HStack {
                            TextField(T("team.items.new_placeholder"), text: $newItemTitle)
                            Button(T("team.action.create")) {
                                let title = newItemTitle.trimmingCharacters(in: .whitespaces)
                                guard !title.isEmpty else { return }
                                newItemTitle = ""
                                Task {
                                    _ = try? await TeamAPI.createItem(
                                        projectID: selectedProjectID.isEmpty ? nil : selectedProjectID,
                                        title: title
                                    )
                                    await reload()
                                }
                            }
                        }
                        List(items) { it in
                            HStack {
                                VStack(alignment: .leading, spacing: 2) {
                                    Text("\(it.itemCode) \(it.title)").font(.body)
                                    Text("\(it.state) · \(it.permission.rawValue)")
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                if it.permission.canEdit && it.state != "done" {
                                    Button(T("team.items.mark_done")) {
                                        Task {
                                            _ = try? await TeamAPI.updateItemState(itemID: it.id, state: "done", expectedVersion: it.version)
                                            await reload()
                                        }
                                    }
                                }
                                if it.permission.canManageShares {
                                    Button(T("team.share.button")) { sharingItem = it }
                                }
                            }
                        }
                    }
                }
                .padding(.horizontal)

                Divider()
                HStack(spacing: 16) {
                    Text("Tokens: \(boot.quota.tokenUsed) / \(boot.quota.tokenLimit)").font(.caption)
                    Text("ASR: \(boot.quota.asrSecondsUsed)s / \(boot.quota.asrSecondsLimit)s").font(.caption)
                    Text("ASR: \(boot.models.defaults.asr) · Text: \(boot.models.defaults.polish) · Vision: \(boot.models.defaults.vision)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button(T("team.mcp.create")) {
                        Task {
                            if let res = try? await TeamAPI.createMCPToken(name: "macOS Agent") {
                                freshMCPToken = res.plain
                                mcpTokens = (try? await TeamAPI.listMCPTokens().tokens) ?? mcpTokens
                            }
                        }
                    }
                }
                .padding(.horizontal)

                if let tok = freshMCPToken {
                    Text(tok).font(.caption.monospaced()).textSelection(.enabled).padding(.horizontal)
                }
            }
            .padding(.vertical, 12)
            .task(id: scope + "|" + selectedProjectID) { await reload() }
            .sheet(item: $sharingItem) { it in
                TeamShareSheet(item: it, members: members.filter { $0.id != boot.user.id })
            }
        } else {
            TeamLoginView()
        }
    }

    private func reload() async {
        projects = (try? await TeamAPI.listProjects()) ?? []
        items = (try? await TeamAPI.listItems(scope: scope, projectID: selectedProjectID.isEmpty ? nil : selectedProjectID)) ?? []
        members = (try? await TeamAPI.listMembers()) ?? []
    }
}

struct TeamShareSheet: View {
    let item: TeamItem
    let members: [TeamMember]
    @Environment(\.dismiss) private var dismiss
    @State private var shares: [TeamShare] = []
    @State private var selectedMemberID = ""
    @State private var permission: TeamPermission = .read

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("\(T("team.share.title")): \(item.title)").font(.headline)
            HStack {
                Picker("", selection: $selectedMemberID) {
                    Text(T("team.share.pick_member")).tag("")
                    ForEach(members) { m in
                        Text(m.displayName.isEmpty ? m.email : m.displayName).tag(m.id)
                    }
                }
                Picker("", selection: $permission) {
                    Text(T("team.perm.read")).tag(TeamPermission.read)
                    Text(T("team.perm.write")).tag(TeamPermission.write)
                }
                .frame(width: 110)
                Button(T("team.action.add")) {
                    guard !selectedMemberID.isEmpty else { return }
                    Task {
                        if let next = try? await TeamAPI.setItemShare(itemID: item.id, targetUserID: selectedMemberID, permission: permission) {
                            shares = next
                        }
                        selectedMemberID = ""
                    }
                }
            }
            List(shares) { s in
                HStack {
                    Text(s.displayName.isEmpty ? s.email : s.displayName)
                    Spacer()
                    Text(s.permission == .write ? T("team.perm.write") : T("team.perm.read"))
                        .foregroundStyle(.secondary)
                    Button(T("team.share.remove")) {
                        Task {
                            try? await TeamAPI.removeItemShare(itemID: item.id, targetUserID: s.targetUserID)
                            shares = (try? await TeamAPI.listItemShares(itemID: item.id)) ?? []
                        }
                    }
                }
            }
            .frame(height: 160)
            HStack {
                Spacer()
                Button(T("team.action.close")) { dismiss() }
            }
        }
        .padding(20)
        .frame(width: 420)
        .task {
            shares = (try? await TeamAPI.listItemShares(itemID: item.id)) ?? []
        }
    }
}
