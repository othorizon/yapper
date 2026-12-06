// build.sh: checks the Sparkle signature of a DMG against the public key in the app (Info.plist SUPublicEDKey), the
// way Sparkle checks it before it installs an update. Ed25519, so CryptoKit verifies what Sparkle's sign_update made.
//   xcrun swift scripts/macos-release/verify-ed25519.swift <public-key-base64> <signature-base64> <file>
import CryptoKit
import Foundation

let args = CommandLine.arguments
guard args.count == 4 else {
    FileHandle.standardError.write("usage: verify-ed25519.swift <public-key-base64> <signature-base64> <file>\n".data(using: .utf8)!)
    exit(2)
}
guard let keyData = Data(base64Encoded: args[1]), keyData.count == 32,
      let key = try? Curve25519.Signing.PublicKey(rawRepresentation: keyData) else {
    FileHandle.standardError.write("not a 32-byte Ed25519 public key\n".data(using: .utf8)!)
    exit(2)
}
guard let signature = Data(base64Encoded: args[2]), signature.count == 64 else {
    FileHandle.standardError.write("not a 64-byte Ed25519 signature\n".data(using: .utf8)!)
    exit(2)
}
guard let file = try? Data(contentsOf: URL(fileURLWithPath: args[3]), options: .mappedIfSafe) else {
    FileHandle.standardError.write("can't read \(args[3])\n".data(using: .utf8)!)
    exit(2)
}
if key.isValidSignature(signature, for: file) {
    print("Sparkle signature OK for \(URL(fileURLWithPath: args[3]).lastPathComponent)")
    exit(0)
}
FileHandle.standardError.write("Sparkle signature does not verify with this public key\n".data(using: .utf8)!)
exit(1)
