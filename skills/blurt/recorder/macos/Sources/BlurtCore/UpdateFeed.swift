import Foundation

/// Where the Mac app asks for updates (docs/design/updates.md, Clients): the signed-in team server's Sparkle appcast for
/// this build's channel and the running process's architecture. Pure, so BlurtCoreTests covers it; App/Updater.swift
/// feeds it to Sparkle.
public enum UpdateFeed {
    /// The channels a build can be made for (scripts/macos-release/build.sh --channel → Info.plist YapperUpdateChannel).
    public static let channels = ["stable", "dev"]

    /// The Info.plist value, or stable when it is missing or unknown: a build only ever sees its own channel.
    public static func channel(_ raw: Any?) -> String {
        guard let s = (raw as? String)?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(), channels.contains(s) else {
            return "stable"
        }
        return s
    }

    /// The architecture this process runs as (a universal app under Rosetta asks for x86_64). The server answers with
    /// that artifact, else the universal one.
    public static var processArch: String {
        #if arch(arm64)
        return "arm64"
        #else
        return "x86_64"
        #endif
    }

    /// `<server>/api/v1/releases/appcast.xml?channel=…&arch=…`; nil without a usable http(s) server URL (no check then).
    public static func appcastURL(server: String, channel: String, arch: String) -> String? {
        let base = server.trimmingCharacters(in: .whitespacesAndNewlines).trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard !base.isEmpty, var c = URLComponents(string: base + "/api/v1/releases/appcast.xml"),
              let scheme = c.scheme?.lowercased(), ["http", "https"].contains(scheme), c.host?.isEmpty == false else { return nil }
        c.queryItems = (c.queryItems ?? []) + [URLQueryItem(name: "channel", value: self.channel(channel)),
                                               URLQueryItem(name: "arch", value: arch)]
        return c.url?.absoluteString
    }

    /// The headers for a feed request: the team server's access token.
    public static func feedHeaders(accessToken: String) -> [String: String] {
        ["Authorization": "Bearer \(accessToken)"]
    }
}
