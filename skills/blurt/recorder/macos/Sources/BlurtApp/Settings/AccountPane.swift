// Settings → Account (App group): signed-in team account, usage quota, and MCP access tokens for connecting
// remote or local coding agents directly to Team Cloud.
import AppKit
import SwiftUI
import BlurtCore

@MainActor
final class AccountModel: ObservableObject {
    @Published var tokens: [TeamMCPToken] = []
    @Published var loadingTokens = false
    @Published var refreshing = false
    @Published var creatingToken = false
    @Published var freshToken: String?
    @Published var freshTokenID: String?
    @Published var copiedToken = false
    @Published var copiedEndpoint = false
    @Published var error: String?

    func load() async {
        await refreshQuota()
        await loadTokens()
    }

    func refreshQuota() async {
        refreshing = true
        defer { refreshing = false }
        await TeamAuthStore.shared.refreshBootstrap()
    }

    func loadTokens() async {
        guard TeamAuthStore.currentCredentials() != nil else { return }
        loadingTokens = true
        defer { loadingTokens = false }
        do {
            tokens = try await TeamAPI.listMCPTokens().tokens
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func createToken() async {
        guard !creatingToken else { return }
        creatingToken = true
        defer { creatingToken = false }
        do {
            let host = Host.current().localizedName ?? "Mac"
            let res = try await TeamAPI.createMCPToken(name: "\(host) Agent")
            freshToken = res.plain
            freshTokenID = res.info.id
            copiedToken = false
            error = nil
            await loadTokens()
        } catch {
            self.error = error.localizedDescription
        }
    }

    func revokeToken(_ id: String) async {
        do {
            try await TeamAPI.revokeMCPToken(id: id)
            tokens.removeAll { $0.id == id }
            if freshTokenID == id {
                freshToken = nil
                freshTokenID = nil
                copiedToken = false
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }
}

struct AccountPane: View {
    @StateObject private var m = AccountModel()
    @ObservedObject private var auth = TeamAuthStore.shared

    private var userDetail: String {
        guard let boot = auth.bootstrap else { return T("settings.account.user.loading") }
        let name = boot.user.displayName.isEmpty ? boot.user.email : boot.user.displayName
        let email = !boot.user.displayName.isEmpty && !boot.user.email.isEmpty ? boot.user.email : nil
        let host = URL(string: auth.serverURL)?.host ?? auth.serverURL
        return [name, email, host.isEmpty ? nil : host].compactMap { $0 }.joined(separator: " · ")
    }

    private var quotaDetail: String {
        guard let q = auth.bootstrap?.quota else { return T("settings.account.quota.detail") }
        let tok = T("settings.account.quota.tokens", Loc.number(Int(clamping: q.tokenUsed)), Loc.number(Int(clamping: q.tokenLimit)))
        let asr = T("settings.account.quota.asr", Loc.number(Int(clamping: q.asrSecondsUsed)), Loc.number(Int(clamping: q.asrSecondsLimit)))
        return "\(tok) · \(asr)"
    }

    private var mcpEndpoint: String {
        let base = auth.serverURL.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        return base.isEmpty ? "/mcp" : "\(base)/mcp"
    }

    var body: some View {
        SettingsPage(.account) {
            SettingsGroup("account.profile", footer: T("team.archival.notice")) {
                SettingRow("account.user", detail: userDetail, icon: "person.crop.circle") {
                    Button(T("team.account.sign_out")) {
                        Task { await auth.signOut() }
                    }
                    .buttonStyle(SettingsOutlinedButtonStyle())
                }
            }

            SettingsGroup("account.usage") {
                SettingRow("account.quota", detail: quotaDetail, icon: "gauge.with.dots.needle.33percent") {
                    if m.refreshing {
                        BrandSpinnerView(size: 10)
                    } else {
                        Button(T("settings.account.refresh")) {
                            Task { await m.refreshQuota() }
                        }
                        .buttonStyle(SettingsOutlinedButtonStyle())
                    }
                }
            }

            SettingsGroup("account.mcp", footer: T("settings.account.mcp.detail"), content: {
                SettingsLine {
                    HStack(spacing: 12) {
                        HStack(spacing: SettingsMetrics.iconGap) {
                            SettingsIcon("link")
                            VStack(alignment: .leading, spacing: 2) {
                                Text(T("settings.account.mcp.endpoint"))
                                    .font(.system(size: SettingsMetrics.titleSize))
                                Text(mcpEndpoint)
                                    .font(.system(size: SettingsMetrics.detailSize).monospaced())
                                    .foregroundStyle(.secondary)
                                    .lineLimit(1)
                                    .truncationMode(.middle)
                                    .textSelection(.enabled)
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        Button(m.copiedEndpoint ? T("action.copied") : T("action.copy")) {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(mcpEndpoint, forType: .string)
                            m.copiedEndpoint = true
                        }
                        .buttonStyle(SettingsOutlinedButtonStyle(compact: true))
                    }
                }

                if let tok = m.freshToken {
                    SettingsLine {
                        VStack(alignment: .leading, spacing: 6) {
                            HStack {
                                Text(T("settings.account.mcp.new_token_notice"))
                                    .font(.system(size: SettingsMetrics.detailSize, weight: .medium))
                                    .foregroundStyle(Color.brandInk)
                                Spacer()
                                Button(m.copiedToken ? T("action.copied") : T("action.copy")) {
                                    NSPasteboard.general.clearContents()
                                    NSPasteboard.general.setString(tok, forType: .string)
                                    m.copiedToken = true
                                }
                                .buttonStyle(SettingsOutlinedButtonStyle(compact: true))
                            }
                            Text(tok)
                                .font(.system(size: 11.5).monospaced())
                                .textSelection(.enabled)
                                .padding(8)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .background(RoundedRectangle(cornerRadius: 6).fill(Color.primary.opacity(0.05)))
                        }
                    }
                }

                if m.loadingTokens && m.tokens.isEmpty {
                    SettingsLine {
                        HStack(spacing: 6) {
                            BrandSpinnerView(size: 10)
                            Text(T("settings.account.mcp.loading"))
                                .font(.system(size: SettingsMetrics.detailSize))
                                .foregroundStyle(.secondary)
                        }
                    }
                } else if m.tokens.isEmpty {
                    SettingsLine {
                        Text(T("settings.account.mcp.empty"))
                            .font(.system(size: SettingsMetrics.detailSize))
                            .foregroundStyle(.secondary)
                    }
                } else {
                    ForEach(m.tokens) { t in
                        SettingsLine {
                            HStack(spacing: 12) {
                                HStack(spacing: SettingsMetrics.iconGap) {
                                    SettingsIcon("key")
                                    VStack(alignment: .leading, spacing: 2) {
                                        Text(t.name.isEmpty ? t.id : t.name)
                                            .font(.system(size: SettingsMetrics.titleSize))
                                            .lineLimit(1)
                                        Text(tokenDetail(t))
                                            .font(.system(size: SettingsMetrics.detailSize))
                                            .foregroundStyle(.secondary)
                                            .lineLimit(1)
                                    }
                                }
                                .frame(maxWidth: .infinity, alignment: .leading)
                                Button(T("settings.account.mcp.revoke")) {
                                    Task { await m.revokeToken(t.id) }
                                }
                                .buttonStyle(SettingsOutlinedButtonStyle(compact: true))
                            }
                        }
                    }
                }
            }, accessory: {
                Button(T("team.mcp.create")) {
                    Task { await m.createToken() }
                }
                .buttonStyle(SettingsOutlinedButtonStyle(compact: true))
                .disabled(m.creatingToken)
            })

            if let err = m.error, !err.isEmpty {
                Text(err)
                    .font(.system(size: SettingsMetrics.detailSize))
                    .foregroundStyle(Color.brandErr)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, SettingsMetrics.boxInset)
                    .padding(.top, 8)
            }
        }
        .task { await m.load() }
    }

    private func tokenDetail(_ t: TeamMCPToken) -> String {
        if let used = t.lastUsedAt, !used.isEmpty {
            return T("settings.account.mcp.last_used", String(used.prefix(10)))
        }
        if !t.createdAt.isEmpty {
            return T("settings.account.mcp.created", String(t.createdAt.prefix(10)))
        }
        return ""
    }
}
