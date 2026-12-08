// Folders inside a store (<store>/sessions/<ts>[-shots|-voice] and its shots/). Cloud projects store local assets
// under $BLURT_HOME/cloud/projects/<id>/.blurt as a managed cache, so missing cache directories are recreated on
// demand by `make`.
import Foundation

public enum StoreFolders {
    /// The key an open batch is kept under: the project's store, spelled one way (symlinks resolved where they exist).
    public static func batchKey(_ store: URL) -> String { store.resolvingSymlinksInPath().standardizedFileURL.path }

    /// A batch folder kept from earlier is still the right one for `store`: it is inside <store>/sessions and on disk.
    public static func stillUsable(_ batchDir: URL, store: URL) -> Bool {
        let d = batchKey(batchDir), s = batchKey(store.appendingPathComponent("sessions"))
        return d.hasPrefix(s + "/") && FileManager.default.fileExists(atPath: batchDir.path)
    }

    /// The store `dir` lies in: the folder above its nearest "sessions" ancestor (nil: not inside a store's sessions).
    public static func store(of dir: URL) -> URL? {
        var u = dir.standardizedFileURL
        while u.path != "/" {
            if u.lastPathComponent == "sessions" { return u.deletingLastPathComponent() }
            u.deleteLastPathComponent()
        }
        return nil
    }

    /// Makes `dir` with any missing parent cache directories. False only on filesystem error.
    @discardableResult
    public static func make(_ dir: URL) -> Bool {
        do { try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true) } catch { return false }
        return true
    }
}
