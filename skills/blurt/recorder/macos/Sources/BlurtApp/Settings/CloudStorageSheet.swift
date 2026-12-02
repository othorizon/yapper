// Settings → Storage → Cloud Storage configuration sheet (Aliyun OSS quick preset & S3-compatible storage).
import AppKit
import SwiftUI
import BlurtCore

@MainActor
protocol CloudStorageFormStore: AnyObject {
    var config: CloudStorageConfig { get }
    var hasCredentials: Bool { get }
    func testConnection(config: CloudStorageConfig, accessKeyID: String, accessKeySecret: String,
                        done: @escaping (Result<(ms: Int, removed: Bool), Scripts.Failure>) -> Void)
    func save(config: CloudStorageConfig, accessKeyID: String?, accessKeySecret: String?) -> Bool
}

extension OSSStore: CloudStorageFormStore {}

@MainActor
final class CloudStorageSheetModel: ObservableObject {
    enum Check: Equatable {
        case idle
        case running
        case ok(Int, Bool)
        case failed(String)
    }

    @Published var preset: CloudStoragePreset
    @Published var region: String
    @Published var endpoint: String
    @Published var bucket: String
    @Published var prefix: String
    @Published var pathStyle: Bool
    @Published var accessKeyID = ""
    @Published var accessKeySecret = ""
    @Published var check: Check = .idle
    @Published var saving = false

    private let store: CloudStorageFormStore
    private(set) var saveTask: Task<Void, Never>?
    private var closed = false

    func cancel() {
        closed = true
        saveTask?.cancel()
        saveTask = nil
    }

    let hasSavedCredentials: Bool
    let wasConfigured: Bool
    private let baseConfig: CloudStorageConfig

    init(store: CloudStorageFormStore) {
        self.store = store
        let c = store.config
        self.baseConfig = c
        self.preset = c.preset
        self.region = c.region
        self.endpoint = c.effectiveEndpoint
        self.bucket = c.bucket
        self.prefix = c.prefix
        self.pathStyle = c.pathStyle
        self.hasSavedCredentials = store.hasCredentials
        self.wasConfigured = c.isConfigured && store.hasCredentials
    }

    var draft: CloudStorageConfig {
        CloudStorageConfig(
            enabled: baseConfig.enabledWhenEditing,
            preset: preset,
            region: region,
            endpoint: endpoint,
            bucket: bucket,
            prefix: prefix,
            pathStyle: preset == .aliyun ? false : pathStyle,
            linkTTLMinutes: baseConfig.linkTTLMinutes,
            cleanupDays: baseConfig.cleanupDays
        )
    }

    func pickPreset(_ p: CloudStoragePreset) {
        guard p != preset else { return }
        preset = p
        check = .idle
        if p == .aliyun {
            if !AliyunOSSRegion.all.contains(where: { $0.id == region }) {
                region = AliyunOSSRegion.all[0].id
            }
            endpoint = AliyunOSSRegion.endpoint(for: region)
            pathStyle = false
        } else {
            if endpoint.contains(".aliyuncs.com") { endpoint = "" }
            if region.isEmpty || AliyunOSSRegion.all.contains(where: { $0.id == region }) {
                region = "us-east-1"
            }
        }
    }

    func pickAliyunRegion(_ r: String) {
        let wasPresetEndpoint = endpoint.isEmpty || AliyunOSSRegion.all.contains(where: { $0.endpoint == endpoint })
            || endpoint == AliyunOSSRegion.endpoint(for: region)
        region = r
        if wasPresetEndpoint {
            endpoint = AliyunOSSRegion.endpoint(for: r)
        }
        check = .idle
    }

    var canTest: Bool {
        draft.problem(accessKeyID: accessKeyID, accessKeySecret: accessKeySecret, hasSavedCredentials: hasSavedCredentials) == nil
    }

    func validationMessage(_ p: CloudStorageConfig.Problem) -> String {
        switch p {
        case .endpoint: return T("settings.storage.cloud.err.endpoint")
        case .bucket: return T("settings.storage.cloud.err.bucket")
        case .region: return T("settings.storage.cloud.err.region")
        case .noCredentials: return T("settings.storage.cloud.err.credentials")
        case .linkTTL: return T("settings.storage.cloud.err.ttl")
        }
    }

    func errorMessage(_ f: Scripts.Failure) -> String {
        switch f.code {
        case "oss_auth": return T("main.error.oss_auth")
        case "oss_no_bucket": return T("main.error.oss_no_bucket")
        case "oss_forbidden": return T("main.error.oss_forbidden")
        case "oss_timeout": return T("main.error.timeout")
        case "oss_network": return T("main.error.oss_network")
        case "oss_no_credentials": return T("main.error.oss_no_credentials")
        default: return f.localized
        }
    }

    @discardableResult
    func test() async -> Bool {
        if let p = draft.problem(accessKeyID: accessKeyID, accessKeySecret: accessKeySecret, hasSavedCredentials: hasSavedCredentials) {
            check = .failed(validationMessage(p))
            return false
        }
        check = .running
        let tested = draft, id = accessKeyID, secret = accessKeySecret
        let result: Result<(ms: Int, removed: Bool), Scripts.Failure> = await withCheckedContinuation { c in
            store.testConnection(config: tested, accessKeyID: id, accessKeySecret: secret) { r in
                c.resume(returning: r)
            }
        }
        guard !closed, !Task.isCancelled else { return false }
        guard draft == tested, accessKeyID == id, accessKeySecret == secret else {
            check = .idle
            return false
        }
        switch result {
        case .success(let probe):
            check = .ok(probe.ms, probe.removed)
            return true
        case .failure(let f):
            check = .failed(errorMessage(f))
            return false
        }
    }

    private var hasSuccessfulCheck: Bool {
        if case .ok = check { return true }
        return false
    }

    func save(then close: @escaping () -> Void) {
        if let p = draft.problem(accessKeyID: accessKeyID, accessKeySecret: accessKeySecret, hasSavedCredentials: hasSavedCredentials) {
            check = .failed(validationMessage(p))
            return
        }
        guard !closed, !saving else { return }
        saving = true
        saveTask = Task { [self] in
            defer { saving = false }
            guard !closed, !Task.isCancelled else { return }
            let needsTest = !wasConfigured || draft.effectiveEndpoint != baseConfig.effectiveEndpoint
                || draft.bucket != baseConfig.bucket || draft.region != baseConfig.region || draft.preset != baseConfig.preset
                || draft.pathStyle != baseConfig.pathStyle || draft.prefix != baseConfig.prefix || !accessKeyID.trimmingCharacters(in: .whitespaces).isEmpty
                || !accessKeySecret.trimmingCharacters(in: .whitespaces).isEmpty
            if needsTest, !hasSuccessfulCheck {
                guard await test() else { return }
                // A second Save accepts the warning without creating another probe.
                if case .ok(_, false) = check { return }
            }
            guard !closed, !Task.isCancelled else { return }
            guard store.save(config: draft, accessKeyID: accessKeyID, accessKeySecret: accessKeySecret) else {
                check = .failed(T("main.error.oss_save_failed"))
                return
            }
            close()
        }
    }
}

struct CloudStorageSheet: View {
    @StateObject private var m: CloudStorageSheetModel
    @State private var confirmRemove = false
    var close: () -> Void

    init(close: @escaping () -> Void) {
        _m = StateObject(wrappedValue: CloudStorageSheetModel(store: OSSStore.shared))
        self.close = close
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(T(m.wasConfigured ? "settings.storage.cloud.sheet.edit_title" : "settings.storage.cloud.sheet.title"))
                .font(.system(size: 17, weight: .semibold))
                .accessibilityAddTraits(.isHeader)
            Text(T("settings.storage.cloud.sheet.note"))
                .font(.system(size: SettingsMetrics.detailSize))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 6)
            form.disabled(m.saving || m.check == .running).padding(.top, 16)
            footer.padding(.top, 18)
        }
        .padding(.horizontal, 22).padding(.top, 20).padding(.bottom, 18)
        .frame(width: 540)
        .fixedSize(horizontal: false, vertical: true)
        .onDisappear { m.cancel() }
        .alert(T("settings.storage.cloud.remove.title"), isPresented: $confirmRemove) {
            Button(T("settings.storage.cloud.remove.confirm"), role: .destructive) {
                if OSSStore.shared.removeConfiguration() {
                    close()
                } else {
                    m.check = .failed(T("main.error.oss_save_failed"))
                }
            }
            Button(T("settings.privacy.cancel"), role: .cancel) {}
        } message: {
            Text(T("settings.storage.cloud.remove.message"))
        }
    }

    private var form: some View {
        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 12, verticalSpacing: 10) {
            GridRow {
                label(T("settings.storage.cloud.provider"))
                ChoicePopup(
                    label: T("settings.storage.cloud.provider"),
                    choices: [
                        (CloudStoragePreset.aliyun, T("settings.storage.cloud.provider.aliyun")),
                        (CloudStoragePreset.s3, T("settings.storage.cloud.provider.s3")),
                    ],
                    selection: Binding(get: { m.preset }, set: { m.pickPreset($0) }),
                    width: 260
                )
            }

            if m.preset == .aliyun {
                GridRow {
                    label(T("settings.storage.cloud.region"))
                    ChoicePopup(
                        label: T("settings.storage.cloud.region"),
                        choices: AliyunOSSRegion.all.map { ($0.id, T($0.nameKey)) },
                        selection: Binding(get: { m.region }, set: { m.pickAliyunRegion($0) }),
                        width: 260
                    )
                }
            } else {
                GridRow {
                    label(T("settings.storage.cloud.region"))
                    TextField("us-east-1", text: Binding(get: { m.region }, set: { m.region = $0; m.check = .idle }))
                        .textFieldStyle(.roundedBorder)
                }
            }

            GridRow {
                label(T("settings.storage.cloud.endpoint"))
                TextField(
                    m.preset == .aliyun ? "https://oss-cn-hangzhou.aliyuncs.com" : "https://s3.amazonaws.com",
                    text: Binding(get: { m.endpoint }, set: { m.endpoint = $0; m.check = .idle })
                )
                .textFieldStyle(.roundedBorder)
            }

            GridRow {
                label(T("settings.storage.cloud.bucket"))
                TextField(T("settings.storage.cloud.bucket.placeholder"), text: Binding(get: { m.bucket }, set: { m.bucket = $0; m.check = .idle }))
                    .textFieldStyle(.roundedBorder)
            }

            GridRow {
                label(T("settings.storage.cloud.prefix"))
                TextField("blurt", text: Binding(get: { m.prefix }, set: { m.prefix = $0; m.check = .idle }))
                    .textFieldStyle(.roundedBorder)
            }

            if m.preset == .s3 {
                GridRow {
                    Color.clear.frame(width: 1, height: 1)
                    Toggle(T("settings.storage.cloud.path_style"), isOn: Binding(get: { m.pathStyle }, set: { m.pathStyle = $0; m.check = .idle }))
                        .toggleStyle(.checkbox)
                }
            }

            GridRow {
                label(T("settings.storage.cloud.ak"))
                TextField(
                    m.hasSavedCredentials ? T("settings.storage.cloud.saved_placeholder") : T("settings.storage.cloud.ak.placeholder"),
                    text: Binding(get: { m.accessKeyID }, set: { m.accessKeyID = $0; m.check = .idle })
                )
                .textFieldStyle(.roundedBorder)
            }

            GridRow {
                label(T("settings.storage.cloud.sk"))
                SecureField(
                    m.hasSavedCredentials ? T("settings.storage.cloud.saved_placeholder") : T("settings.storage.cloud.sk.placeholder"),
                    text: Binding(get: { m.accessKeySecret }, set: { m.accessKeySecret = $0; m.check = .idle })
                )
                .textFieldStyle(.roundedBorder)
            }
        }
    }

    private var footer: some View {
        VStack(alignment: .leading, spacing: 10) {
            if case .ok(let ms, let removed) = m.check {
                HStack(spacing: 6) {
                    StatusDot(tone: .good)
                    Text(removed ? T("settings.storage.cloud.test_ok", ms) : T("settings.storage.cloud.probe_kept"))
                        .font(.system(size: SettingsMetrics.detailSize))
                        .foregroundStyle(.secondary)
                }
            } else if case .failed(let msg) = m.check {
                HStack(spacing: 6) {
                    StatusDot(tone: .bad)
                    Text(msg)
                        .font(.system(size: SettingsMetrics.detailSize))
                        .foregroundStyle(Color.brandAttnInk)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            HStack(spacing: 8) {
                if m.wasConfigured {
                    Button(T("settings.storage.cloud.remove")) { confirmRemove = true }
                        .disabled(m.saving || m.check == .running)
                        .buttonStyle(SettingsOutlinedButtonStyle())
                }
                Button {
                    Task { await m.test() }
                } label: {
                    HStack(spacing: 6) {
                        if case .running = m.check { BrandSpinnerView(size: 10) }
                        Text(T("settings.storage.cloud.test"))
                    }
                }
                .buttonStyle(SettingsOutlinedButtonStyle())
                .disabled(!m.canTest || m.check == .running || m.saving)

                Spacer()

                Button(T("settings.privacy.cancel")) { m.cancel(); close() }
                    .buttonStyle(SettingsOutlinedButtonStyle())
                    .keyboardShortcut(.cancelAction)

                Button(T("settings.storage.cloud.save")) { m.save(then: close) }
                    .buttonStyle(SettingsPrimaryButtonStyle())
                    .disabled(!m.canTest || m.check == .running || m.saving)
                    .keyboardShortcut(.defaultAction)
            }
        }
    }

    private func label(_ text: String) -> some View {
        Text(text)
            .font(.system(size: SettingsMetrics.titleSize))
            .frame(minWidth: 110, alignment: .trailing)
    }
}
