// Settings → Projects (Features, after Recording & Items: projects are where items are filed, so the pane is there only
// while the Recording capability is on): Cloud projects in Team Cloud, managed like macOS's Login Items list.
//   Projects: a heading with New Project… at its right end, then one box, a project per row — its folder glyph in the
//   project's colour (ProjectLook, as in the main window's sidebar) in the page's icon gutter, its name, and under it its
//   key / sharing status. Nothing is drawn on a row at rest: the pointer over it shows its ⋯ menu (Share…, Rename,
//   Send New Snaps Here, Delete Project… — the same as its context menu); a click selects it (the brand tint, §3.3).
//   Rename (the menus, or Return on the selected owned row) turns the name into a field in place.
//   Snaps and voice notes: where new ones go — one pop-up row (a writable project, or Unassigned); only while the Cards
//   capability is on (SettingsCatalog.rowShown).
import AppKit
import SwiftUI
import BlurtCore

@MainActor
final class ProjectsModel: ObservableObject {
    /// the pane's model while it is made (tests: `projectsselect N` selects a row for a screenshot)
    static weak var shown: ProjectsModel?
    @Published var projects: [Project] = []
    /// the current project's id, or "inbox": none — captures go to Unassigned
    @Published var current: String = "inbox"
    @Published var selected: String?
    @Published var error: String?

    init() {
        reload()
        Self.shown = self
    }

    func reload() {
        let s = ProjectStore.shared
        s.reload()
        projects = s.ordered
        current = s.currentID ?? "inbox"
        if let id = selected, !projects.contains(where: { $0.id == id }) { selected = nil }
    }

    private func run(_ f: @escaping () async throws -> Void) {
        Task { @MainActor in
            do { try await f(); error = nil } catch { self.error = peopleText(error, context: "projects") }
            reload()
        }
    }

    func setCurrent(_ id: String) {
        let target: String? = id == "inbox" ? nil : id
        run {
            try await ProjectStore.shared.use(target)
            await MainActor.run {
                ProjectRouting.shared.picked(target)
                island.projectChanged()
            }
        }
    }

    /// Delete a cloud project (owner only) or remove a local legacy project.
    func delete(_ p: Project) {
        Task { @MainActor in
            do {
                if p.isCloud {
                    try await TeamSyncStore.shared.deleteProject(id: p.id)
                } else {
                    _ = try await ProjectStore.shared.remove(p.id)
                }
                error = nil
                if selected == p.id { selected = nil }
                reload()
                emit(["event": "project_removed", "id": p.id, "via": "settings"])
            } catch {
                self.error = error.localizedDescription
                reload()
            }
        }
    }

    /// Rename an owned project (synced to Team Server for cloud projects).
    func rename(_ p: Project, to raw: String) {
        let name = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !name.isEmpty, name != p.name, p.isOwner else { return }
        Task { @MainActor in
            do {
                if p.isCloud {
                    try await TeamSyncStore.shared.renameProject(id: p.id, to: name)
                } else {
                    try await ProjectStore.shared.update(p.id, ["name": name])
                }
                error = nil
                emit(["event": "project_renamed", "id": p.id, "via": "settings"])
            } catch {
                self.error = error.localizedDescription
            }
            reload()
        }
    }

    static func subtitle(for p: Project) -> String {
        if p.isSharedWithMe {
            let perm = p.canEdit ? T("team.perm.write") : T("team.perm.read")
            let who = p.ownerName.isEmpty ? perm : T("team.shared_by_perm", p.ownerName, perm)
            return p.key.isEmpty ? who : "\(p.key) · \(who)"
        }
        if p.isCloud, let v = ProjectVisibility(rawValue: p.visibility) {
            let label = T("team.visibility.\(v.rawValue)")
            return p.key.isEmpty ? label : "\(p.key) · \(label)"
        }
        return p.key
    }
}

struct ProjectsPane: View {
    @StateObject var m = ProjectsModel()
    @ObservedObject private var features = SettingsFeatures.shared
    @State private var hovered: String?
    /// the project whose name is a field now, and what is typed in it
    @State private var editing: String?
    @State private var draft = ""
    @State private var showNewProject = false
    @State private var sharingTarget: TeamShareTarget?
    @State private var confirmingDelete: Project?
    @FocusState private var fieldFocused: Bool

    func startRename(_ p: Project) {
        guard p.isOwner else { return }
        m.selected = p.id
        draft = p.name
        editing = p.id
        DispatchQueue.main.async { fieldFocused = true }
    }
    func commitRename(_ p: Project) {
        guard editing == p.id else { return }
        editing = nil
        m.rename(p, to: draft)
    }

    var body: some View {
        let writableProjects = m.projects.filter(\.canEdit)
        SettingsPage(.projects) {
            SettingsGroup("projects.list", title: T("settings.projects.list_heading"), footer: T("settings.general.projects.hint"), content: {
                if m.projects.isEmpty {
                    SettingsLine { Text(T("settings.projects.empty")).font(.system(size: SettingsMetrics.detailSize)).foregroundStyle(.secondary) }
                }
                ForEach(m.projects, id: \.id) { p in row(p) }
                // Return on the selected owned row renames it
                if editing == nil, let id = m.selected, let p = m.projects.first(where: { $0.id == id && $0.isOwner }) {
                    Button("") { startRename(p) }.keyboardShortcut(.return, modifiers: [])
                        .opacity(0).frame(width: 0, height: 0).accessibilityHidden(true)
                }
            }, accessory: {
                Button(T("project.new_project")) { showNewProject = true }
                    .buttonStyle(SettingsOutlinedButtonStyle(compact: true))
            })

            if SettingsCatalog.rowShown("projects.capture_into", off: features.off) {
                SettingsGroup("projects.capture", title: T("settings.projects.capture_heading")) {
                    SettingRow("projects.capture_into", title: T("settings.projects.capture_row")) {
                        ChoicePopup(label: T("settings.general.capture_into"),
                                    choices: writableProjects.map { ($0.id, $0.name) } + [("inbox", T("project.inbox"))],
                                    selection: Binding(get: { m.current }, set: { m.setCurrent($0) }),
                                    dividers: writableProjects.isEmpty ? [] : [writableProjects.count])
                    }
                }
            }

            if let e = m.error {
                Text(e).font(.system(size: SettingsMetrics.detailSize)).foregroundStyle(Color.brandErr)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, SettingsMetrics.boxInset).padding(.top, 8)
            }
        }
        .onAppear { m.reload() }
        .onReceive(NotificationCenter.default.publisher(for: TeamSyncStore.changed)) { _ in m.reload() }
        .sheet(isPresented: $showNewProject) {
            NewProjectSheet { _ in
                showNewProject = false
                m.reload()
            }
            .buttonStyle(.automatic)
        }
        .sheet(item: $sharingTarget) { target in
            TeamShareSheet(target: target) {
                sharingTarget = nil
                m.reload()
            }
            .buttonStyle(.automatic)
        }
        .alert(T("main.project.delete_confirm.title", confirmingDelete?.name ?? ""),
               isPresented: Binding(get: { confirmingDelete != nil }, set: { if !$0 { confirmingDelete = nil } }),
               presenting: confirmingDelete) { p in
            Button(T("main.project.delete_confirm.action"), role: .destructive) {
                confirmingDelete = nil
                m.delete(p)
            }
            Button(T("action.cancel"), role: .cancel) { confirmingDelete = nil }
        } message: { _ in
            Text(T("main.project.delete_confirm.message"))
        }
    }

    /// A project: its folder in its colour, its name, its key/sharing status under it; its ⋯ only under the pointer.
    func row(_ p: Project) -> some View {
        let selected = m.selected == p.id
        let sub = ProjectsModel.subtitle(for: p)
        return SettingsLine(padding: 7) {
            HStack(spacing: 14) {
                HStack(spacing: SettingsMetrics.iconGap) {
                    Image(nsImage: IslandGlyph.project(ProjectLook.color(p)).image(size: 16, color: .labelColor) ?? NSImage())
                        .frame(width: SettingsMetrics.iconSlot).accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 1) {
                        if editing == p.id {
                            TextField(T("main.project.rename"), text: $draft)
                                .textFieldStyle(.roundedBorder).font(.system(size: SettingsMetrics.titleSize))
                                .focused($fieldFocused)
                                .onSubmit { commitRename(p) }
                                .onExitCommand { editing = nil }
                                .onChange(of: fieldFocused) { f in if !f { commitRename(p) } }
                        } else {
                            Text(p.name).font(.system(size: SettingsMetrics.titleSize)).foregroundStyle(.primary)
                                .lineLimit(1).truncationMode(.tail)
                                .gridProbe(.iconText, p.name)
                        }
                        if !sub.isEmpty {
                            Text(sub).font(.system(size: SettingsMetrics.detailSize))
                                .foregroundStyle(.secondary)
                                .lineLimit(1).truncationMode(.tail)
                        }
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                if p.isOwner || p.canEdit {
                    RowMenu(label: T("settings.projects.more"), visible: hovered == p.id || selected) { items(p) }
                        .gridProbe(.trailing, p.name)
                }
            }
        }
        .background(
            Rectangle().fill(selected ? Color.brandTint : Color.clear)
                .padding(.horizontal, -SettingsMetrics.boxInset)
        )
        .contentShape(Rectangle())
        .onHover { inside in
            if inside { hovered = p.id } else if hovered == p.id { hovered = nil }
        }
        .simultaneousGesture(TapGesture().onEnded { m.selected = p.id })
        .help(p.key.isEmpty ? p.name : T("settings.projects.key_help", p.key))
        .contextMenu { if p.isOwner || p.canEdit { items(p) } }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(p.name)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    /// A project's actions: its ⋯ menu and its context menu alike.
    @ViewBuilder func items(_ p: Project) -> some View {
        if p.isOwner {
            Button(T("team.share.menu")) { sharingTarget = .project(id: p.id, title: p.name) }
            Button(T("main.project.rename")) { startRename(p) }
        }
        if p.canEdit {
            Button(T("settings.projects.make_current")) { m.setCurrent(p.id) }.disabled(m.current == p.id)
        }
        if p.isOwner {
            Divider()
            Button(T("main.project.delete"), role: .destructive) { confirmingDelete = p }
        }
    }
}
