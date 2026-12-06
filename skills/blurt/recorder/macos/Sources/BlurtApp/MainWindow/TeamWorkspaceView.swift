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

/// Pure Team Cloud sign-in sheet (EAT Portal OIDC).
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

/// Target of TeamShareSheet: either a Cloud Project or a Cloud Item.
enum TeamShareTarget: Identifiable, Equatable {
    case item(id: String, title: String)
    case project(id: String, title: String)

    var id: String {
        switch self {
        case .item(let id, _): return "item:\(id)"
        case .project(let id, _): return "project:\(id)"
        }
    }

    var title: String {
        switch self {
        case .item(_, let title), .project(_, let title): return title
        }
    }
}

/// Share management sheet for a Cloud Project or Cloud Item (2-level ACL: read / write).
struct TeamShareSheet: View {
    let target: TeamShareTarget
    var onClose: (() -> Void)? = nil

    @Environment(\.dismiss) private var dismiss
    @State private var members: [TeamMember] = []
    @State private var shares: [TeamShare] = []
    @State private var selectedMemberID = ""
    @State private var permission: TeamPermission = .read
    @State private var loading = true
    @State private var saving = false
    @State private var errorText: String?
    /// A cloud project's visibility (nil for items); members only matter while invite-only.
    @State private var visibility: ProjectVisibility?
    /// A widening change waiting for the owner to confirm, with how many entries it would expose.
    @State private var pendingVisibility: (to: ProjectVisibility, affected: Int)?
    /// A cloud project's daily report switch (nil for items).
    @State private var dailyReport: Bool?
    /// A cloud project's standing overview switch (nil for items).
    @State private var overview: Bool?

    private var projectID: String? {
        if case .project(let id, _) = target { return id }
        return nil
    }

    private var showsMembers: Bool { projectID == nil || visibility == nil || visibility?.usesInvitations == true }

    private var availableMembers: [TeamMember] {
        let me = TeamAuthStore.shared.bootstrap?.user.id ?? ""
        return members.filter { $0.id != me }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(T("team.share.title")).font(.system(size: 16, weight: .semibold))
                Text(target.title)
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }

            if let current = visibility {
                VStack(alignment: .leading, spacing: 6) {
                    Text(T("team.visibility.title")).font(.system(size: 12, weight: .medium)).foregroundStyle(.secondary)
                    Picker("", selection: Binding(get: { current }, set: { changeVisibility(to: $0) })) {
                        ForEach(ProjectVisibility.allCases, id: \.self) { v in
                            VStack(alignment: .leading, spacing: 1) {
                                Text(T("team.visibility.\(v.rawValue)")).font(.system(size: 13))
                                Text(T("team.visibility.\(v.rawValue).detail")).font(.system(size: 11)).foregroundStyle(.secondary)
                            }
                            .tag(v)
                        }
                    }
                    .pickerStyle(.radioGroup)
                    .labelsHidden()
                    .disabled(saving || loading)
                }
            }

            if let on = dailyReport {
                Toggle(isOn: Binding(get: { on }, set: { changeDailyReport(to: $0) })) {
                    VStack(alignment: .leading, spacing: 1) {
                        Text(T("team.daily_report.title")).font(.system(size: 13))
                        Text(T("team.daily_report.detail")).font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
                .toggleStyle(.checkbox)
                .disabled(saving || loading)
            }

            if let on = overview {
                Toggle(isOn: Binding(get: { on }, set: { changeOverview(to: $0) })) {
                    VStack(alignment: .leading, spacing: 1) {
                        Text(T("team.overview.title")).font(.system(size: 13))
                        Text(T("team.overview.detail")).font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
                .toggleStyle(.checkbox)
                .disabled(saving || loading)
            }

            if showsMembers {
            HStack(spacing: 8) {
                Picker("", selection: $selectedMemberID) {
                    Text(T("team.share.pick_member")).tag("")
                    ForEach(availableMembers) { m in
                        Text(m.displayName.isEmpty ? m.email : m.displayName).tag(m.id)
                    }
                }
                .labelsHidden()
                .disabled(saving || loading)

                Picker("", selection: $permission) {
                    Text(T("team.perm.read")).tag(TeamPermission.read)
                    Text(T("team.perm.write")).tag(TeamPermission.write)
                }
                .labelsHidden()
                .frame(width: 108)
                .disabled(saving || loading)

                Button(T("team.action.add")) {
                    addShare()
                }
                .disabled(selectedMemberID.isEmpty || saving || loading)
            }

            Group {
                if loading {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small)
                        Text(T("team.share.loading")).font(.callout).foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if shares.isEmpty {
                    Text(projectID == nil ? T("team.share.empty") : T("team.share.no_invites"))
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    List(shares) { s in
                        HStack {
                            VStack(alignment: .leading, spacing: 1) {
                                Text(s.displayName.isEmpty ? s.email : s.displayName)
                                    .font(.system(size: 13))
                                if !s.displayName.isEmpty && !s.email.isEmpty {
                                    Text(s.email).font(.system(size: 11)).foregroundStyle(.secondary)
                                }
                            }
                            Spacer()
                            Text(s.permission == .write ? T("team.perm.write") : T("team.perm.read"))
                                .font(.system(size: 12))
                                .foregroundStyle(.secondary)
                            Button(T("team.share.remove")) {
                                removeShare(userID: s.targetUserID)
                            }
                            .controlSize(.small)
                            .disabled(saving)
                        }
                    }
                    .listStyle(.inset)
                }
            }
            .frame(height: 170)
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.primary.opacity(0.08)))
            }

            if let err = errorText, !err.isEmpty {
                Text(err)
                    .font(.system(size: 12))
                    .foregroundStyle(Color.brandErr)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack {
                Spacer()
                Button(T("team.action.close")) {
                    if let onClose { onClose() } else { dismiss() }
                }
                .keyboardShortcut(.cancelAction)
            }
        }
        .padding(20)
        .frame(width: 440)
        .task { await loadInitial() }
        .alert(T("team.visibility.confirm.title", target.title),
               isPresented: Binding(get: { pendingVisibility != nil }, set: { if !$0 { pendingVisibility = nil } })) {
            Button(T("action.cancel"), role: .cancel) { pendingVisibility = nil }
            Button(T("team.visibility.confirm.change")) {
                if let to = pendingVisibility?.to { changeVisibility(to: to, confirm: true) }
                pendingVisibility = nil
            }
        } message: {
            Text(TP("main.visibility.confirm.detail", pendingVisibility?.affected ?? 0))
        }
    }

    private func changeVisibility(to newValue: ProjectVisibility, confirm: Bool = false) {
        guard let id = projectID, newValue != visibility || confirm, !saving else { return }
        saving = true
        errorText = nil
        Task {
            defer { saving = false }
            do {
                switch try await TeamSyncStore.shared.setProjectVisibility(id: id, to: newValue, confirm: confirm) {
                case .changed:
                    visibility = newValue
                case .confirmRequired(let affected) where affected == 0:
                    if try await TeamSyncStore.shared.setProjectVisibility(id: id, to: newValue, confirm: true) == .changed {
                        visibility = newValue
                    }
                case .confirmRequired(let affected):
                    pendingVisibility = (newValue, affected)
                }
            } catch {
                errorText = error.localizedDescription
            }
        }
    }

    private func changeDailyReport(to on: Bool) {
        guard let id = projectID, on != dailyReport, !saving else { return }
        saving = true
        errorText = nil
        Task {
            defer { saving = false }
            do {
                try await TeamSyncStore.shared.setProjectDailyReport(id: id, enabled: on)
                dailyReport = on
            } catch {
                errorText = error.localizedDescription
            }
        }
    }

    private func changeOverview(to on: Bool) {
        guard let id = projectID, on != overview, !saving else { return }
        saving = true
        errorText = nil
        Task {
            defer { saving = false }
            do {
                try await TeamSyncStore.shared.setProjectOverview(id: id, enabled: on)
                overview = on
            } catch {
                errorText = error.localizedDescription
            }
        }
    }

    private func loadInitial() async {
        if let id = projectID {
            visibility = TeamSyncStore.shared.visibility(of: id) ?? .private
            dailyReport = TeamSyncStore.shared.dailyReportEnabled(of: id)
            overview = TeamSyncStore.shared.overviewEnabled(of: id)
        }
        loading = true
        errorText = nil
        defer { loading = false }
        do {
            async let loadedShares: [TeamShare] = {
                switch target {
                case .item(let id, _): return try await TeamAPI.listItemShares(itemID: id)
                case .project(let id, _): return try await TeamAPI.listProjectShares(projectID: id)
                }
            }()
            var knownMembers = TeamSyncStore.shared.members
            if knownMembers.isEmpty {
                knownMembers = (try? await TeamAPI.listMembers()) ?? []
            }
            members = knownMembers
            shares = try await loadedShares
        } catch {
            errorText = error.localizedDescription
        }
    }

    private func addShare() {
        let uid = selectedMemberID
        guard !uid.isEmpty, !saving else { return }
        saving = true
        errorText = nil
        Task {
            defer { saving = false }
            do {
                switch target {
                case .item(let id, _):
                    shares = try await TeamAPI.setItemShare(itemID: id, targetUserID: uid, permission: permission)
                case .project(let id, _):
                    shares = try await TeamAPI.setProjectShare(projectID: id, targetUserID: uid, permission: permission)
                }
                selectedMemberID = ""
                TeamSyncStore.shared.pullNow()
            } catch {
                errorText = error.localizedDescription
            }
        }
    }

    private func removeShare(userID: String) {
        guard !saving else { return }
        saving = true
        errorText = nil
        Task {
            defer { saving = false }
            do {
                switch target {
                case .item(let id, _):
                    try await TeamAPI.removeItemShare(itemID: id, targetUserID: userID)
                    shares = try await TeamAPI.listItemShares(itemID: id)
                case .project(let id, _):
                    try await TeamAPI.removeProjectShare(projectID: id, targetUserID: userID)
                    shares = try await TeamAPI.listProjectShares(projectID: id)
                }
                TeamSyncStore.shared.pullNow()
            } catch {
                errorText = error.localizedDescription
            }
        }
    }
}

/// Sheet for creating a new Cloud Project in Team Cloud mode (replaces local Open Folder…).
struct NewProjectSheet: View {
    var close: (Project?) -> Void

    @State private var name = ""
    @State private var key = ""
    @State private var descriptionText = ""
    @State private var visibility: ProjectVisibility = .private
    @State private var creating = false
    @State private var errorText: String?
    @FocusState private var nameFocused: Bool

    private var trimmedName: String { name.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var normalizedKey: String {
        key.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
    }
    private var keyValid: Bool {
        let k = normalizedKey
        if k.isEmpty { return true }
        guard k.count >= 2, k.count <= 5, k != "IN", let first = k.first, first.isASCII, first.isLetter else {
            return false
        }
        return k.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(T("main.new_project.title"))
                .font(.system(size: 17, weight: .semibold))
                .accessibilityAddTraits(.isHeader)
            Text(T("main.new_project.subtitle"))
                .font(.system(size: 12))
                .foregroundStyle(.secondary)
                .padding(.top, 4)

            VStack(alignment: .leading, spacing: 10) {
                VStack(alignment: .leading, spacing: 4) {
                    Text(T("main.project.name")).font(.system(size: 12, weight: .medium)).foregroundStyle(.secondary)
                    TextField(T("team.projects.new_placeholder"), text: $name)
                        .textFieldStyle(.roundedBorder)
                        .focused($nameFocused)
                        .onSubmit(create)
                }

                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 6) {
                        Text(T("main.project.key")).font(.system(size: 12, weight: .medium)).foregroundStyle(.secondary)
                        Text(T("main.new_project.key_hint")).font(.system(size: 11)).foregroundStyle(.tertiary)
                    }
                    TextField(T("main.new_project.key_placeholder"), text: $key)
                        .textFieldStyle(.roundedBorder)
                        .font(.system(size: 13).monospaced())
                        .frame(width: 140)
                        .onChange(of: key) { val in
                            let clean = val.uppercased().filter { $0.isASCII && ($0.isLetter || $0.isNumber) }
                            let capped = String(clean.prefix(5))
                            if capped != val { key = capped }
                        }
                    if !keyValid {
                        Text(normalizedKey == "IN" ? T("main.project.key.taken") : T("main.project.key.invalid"))
                            .font(.system(size: 11))
                            .foregroundStyle(Color.brandErr)
                    }
                }

                VStack(alignment: .leading, spacing: 4) {
                    Text(T("main.project.description")).font(.system(size: 12, weight: .medium)).foregroundStyle(.secondary)
                    ZStack(alignment: .topLeading) {
                        TextEditor(text: $descriptionText)
                            .font(.system(size: 13))
                            .scrollContentBackground(.hidden)
                            .padding(4)
                        if descriptionText.isEmpty {
                            Text(T("main.project.description.placeholder"))
                                .font(.system(size: 13))
                                .foregroundStyle(.tertiary)
                                .padding(.horizontal, 9)
                                .padding(.vertical, 4)
                                .allowsHitTesting(false)
                        }
                    }
                    .frame(height: 76)
                    .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(Color(nsColor: .textBackgroundColor)))
                    .overlay(RoundedRectangle(cornerRadius: 6, style: .continuous).strokeBorder(Color.primary.opacity(0.12)))
                }

                VStack(alignment: .leading, spacing: 4) {
                    Text(T("team.visibility.title")).font(.system(size: 12, weight: .medium)).foregroundStyle(.secondary)
                    Picker("", selection: $visibility) {
                        ForEach([ProjectVisibility.private, .inviteOnly, .public], id: \.self) { v in
                            Text(T("team.visibility.\(v.rawValue)")).tag(v)
                        }
                    }
                    .labelsHidden()
                    .frame(width: 160)
                    Text(T("team.visibility.\(visibility.rawValue).detail")).font(.system(size: 11)).foregroundStyle(.secondary)
                }
            }
            .padding(.top, 14)

            HStack(spacing: 10) {
                if let err = errorText, !err.isEmpty {
                    Text(err).font(.system(size: 12)).foregroundStyle(Color.brandErr).lineLimit(2)
                }
                if creating { BrandSpinnerView(size: 12) }
                Spacer()
                Button(T("action.cancel")) { close(nil) }
                    .keyboardShortcut(.cancelAction)
                    .disabled(creating)
                Button(T("main.new_project.create"), action: create)
                    .keyboardShortcut(.defaultAction)
                    .disabled(trimmedName.isEmpty || !keyValid || creating)
            }
            .padding(.top, 16)
        }
        .padding(.horizontal, 22)
        .padding(.top, 20)
        .padding(.bottom, 18)
        .frame(width: 440)
        .onAppear { nameFocused = true }
    }

    private func create() {
        let projectName = trimmedName
        guard !projectName.isEmpty, keyValid, !creating else { return }
        creating = true
        errorText = nil
        let projectKey = normalizedKey
        let desc = descriptionText.trimmingCharacters(in: .whitespacesAndNewlines)
        Task {
            do {
                let created = try await TeamSyncStore.shared.createProject(
                    name: projectName,
                    key: projectKey,
                    description: desc,
                    visibility: visibility
                )
                creating = false
                close(ProjectStore.shared.project(id: created.id))
            } catch {
                creating = false
                errorText = error.localizedDescription
            }
        }
    }
}
