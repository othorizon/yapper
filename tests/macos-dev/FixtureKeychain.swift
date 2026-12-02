// Compiled only into the test runner's scratch copy of BlurtApp. Every operation is scoped to a new,
// private keychain. Record service names and query type only. No application password values are logged.
import Foundation
import Security

enum FixtureKeychain {
    static let store: SecKeychain = {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".keychain-db")
        let password = UUID().uuidString
        var result: SecKeychain?
        precondition(SecKeychainCreate(path.path, UInt32(password.utf8.count), password, false, nil, &result) == errSecSuccess)
        SecKeychainSetUserInteractionAllowed(false)
        return result!
    }()
    private static let lock = NSLock()
    private static var entries: [String] = []
    static func reset() { lock.lock(); entries.removeAll(); lock.unlock() }
    static var calls: [String] { lock.lock(); defer { lock.unlock() }; return entries }

    private static func scoped(_ input: CFDictionary, _ operation: String) -> CFDictionary {
        var query = input as NSDictionary as! [String: Any]
        let service = query[kSecAttrService as String] as? String ?? "<missing service>"
        let kind = query[kSecReturnData as String] as? Bool == true ? "secret" : operation
        lock.lock(); entries.append("\(kind) \(service)"); lock.unlock()
        if operation == "add" { query[kSecUseKeychain as String] = store }
        else { query[kSecMatchSearchList as String] = [store] }
        return query as CFDictionary
    }
    static func match(_ q: CFDictionary, _ result: UnsafeMutablePointer<CFTypeRef?>?) -> OSStatus {
        Security.SecItemCopyMatching(scoped(q, "metadata"), result)
    }
    static func add(_ q: CFDictionary, _ result: UnsafeMutablePointer<CFTypeRef?>?) -> OSStatus {
        Security.SecItemAdd(scoped(q, "add"), result)
    }
    static func update(_ q: CFDictionary, _ v: CFDictionary) -> OSStatus {
        Security.SecItemUpdate(scoped(q, "update"), v)
    }
    static func remove(_ q: CFDictionary) -> OSStatus { Security.SecItemDelete(scoped(q, "delete")) }
}
