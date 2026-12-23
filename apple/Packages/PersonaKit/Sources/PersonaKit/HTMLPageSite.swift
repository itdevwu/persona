import Foundation

/// An .html preview's own address (#38241, docs/apple/ios.md「File viewer」): the page is shown at its path on the computer
/// under an address only its preview answers (`scheme://host/<path>`), so what its script asks for by a relative path
/// (`fetch("data.json")`, `img.src = "shots/a.png"`, a module's `import`) has somewhere to go, and the page has an origin
/// of its own (an about:blank page has an opaque one, where `localStorage` throws). The preview reads those files from
/// the computer through the hub, but only these: in the page's folder or below it, no hidden file or folder on the way,
/// a kind of file a web page loads, at most `maxFileBytes` each and `maxFiles` in one showing.
public nonisolated enum HTMLPageSite {
    public static let scheme = "persona-page"
    public static let host = "file"
    public static let maxFiles = 512
    public static let maxFileBytes = HTMLResources.maxFileBytes

    /// The files a page may load from beside it: markup, style, scripts, data, pictures, fonts and media.
    public static let types: Set<String> = [
        "html", "htm", "css", "js", "mjs", "json", "map", "txt", "csv", "tsv", "md", "xml", "wasm",
        "svg", "png", "jpg", "jpeg", "gif", "webp", "avif", "bmp", "ico",
        "woff", "woff2", "ttf", "otf",
        "mp3", "wav", "ogg", "oga", "m4a", "aac", "mp4", "m4v", "webm", "mov",
    ]

    /// The folder a page's address answers for: the page's folder as its computer writes it, or nil when the page's
    /// path is refused (`HTMLReadScope.normalize`), and then the page gets no address and nothing beside it is read.
    public static func folder(ofPage page: String) -> String? {
        HTMLReadScope.pageFolder(page, home: nil)
    }

    /// The page's address: its absolute path on the computer, percent-encoded.
    public static func address(of path: String) -> URL? {
        var c = URLComponents()
        c.scheme = scheme
        c.host = host
        c.path = path.hasPrefix("/") ? path : "/" + path
        return c.url
    }

    /// Whether `url` is the page at `address` (another fragment of it included: a link to a part of the page).
    public static func isPage(_ url: URL, _ address: URL) -> Bool {
        var a = URLComponents(url: url, resolvingAgainstBaseURL: false), b = URLComponents(url: address, resolvingAgainstBaseURL: false)
        a?.fragment = nil
        b?.fragment = nil
        return a != nil && a?.url == b?.url
    }

    /// The file on the computer a request from the page is for, or nil when the page may not have it: another scheme or
    /// host, not below `folder` (the page's folder, absolute), a hidden name (`.git`, `.env`) below it, or not one of
    /// `types`. Each segment is decoded on its own, so an encoded slash or dot (`..%2F`, `%2E%2E`) cannot climb out.
    /// `scope` (scripts and network both on): the file must also be one it reads, the same check as the files read in
    /// first (`HTMLReadScope.reads`), so a page in `/` or the home folder gets nothing from a subfolder either way.
    public static func file(for url: URL, folder: String, scope: HTMLReadScope? = nil) -> String? {
        // A folder that is not a computer's absolute path (empty, relative, refused) holds nothing: never every path.
        guard let folder = HTMLReadScope.normalize(folder) else { return nil }
        guard url.scheme?.lowercased() == scheme, url.host?.lowercased() == host,
              let encoded = URLComponents(url: url, resolvingAgainstBaseURL: false)?.percentEncodedPath else { return nil }
        var parts: [String] = []
        for raw in encoded.split(separator: "/", omittingEmptySubsequences: true) {
            guard let part = String(raw).removingPercentEncoding, !part.isEmpty, part != ".", part != "..",
                  !part.contains("/"), !part.contains("\\"), !part.contains("\0") else { return nil }
            parts.append(part)
        }
        let root = folder.split(separator: "/", omittingEmptySubsequences: true).map(String.init)
        guard parts.count > root.count, Array(parts.prefix(root.count)) == root,
              parts.dropFirst(root.count).allSatisfy({ !$0.hasPrefix(".") }),
              types.contains((parts[parts.count - 1] as NSString).pathExtension.lowercased()) else { return nil }
        let joined = parts.joined(separator: "/")
        // A Windows file keeps its drive (C:/…) and a share's file its two slashes (//server/share/…).
        let path = HTMLReadScope.drive(of: joined) != nil ? joined : (folder.hasPrefix("//") ? "//" : "/") + joined
        if let scope, !scope.reads(path) { return nil }
        return path
    }
}
