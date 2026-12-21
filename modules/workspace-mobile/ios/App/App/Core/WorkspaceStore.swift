import Foundation
import CryptoKit
import SQLite3

public enum WorkspaceFailure: LocalizedError {
    case invalid(String)
    case refusedEdit(String)
    public var errorDescription: String? {
        switch self {
        case .invalid(let message), .refusedEdit(let message): return message
        }
    }
    public var code: String? {
        if case .refusedEdit = self { return "workspace.edit_refused" }
        return nil
    }
}

/// Called on the plugin's serial queue, never the WebKit/main thread.
public final class WorkspaceStore {
    public let base: URL
    public let working: URL
    private let files = FileManager.default
    private var database: OpaquePointer?
    private let maxTextBytes = 4 * 1024 * 1024
    private let rootRef = "device-drafts"

    public init(base: URL) throws {
        self.base = base.resolvingSymlinksInPath().standardizedFileURL
        working = self.base.appendingPathComponent("working", isDirectory: true)
        for folder in ["working", "payloads", "recovery", "journal"] {
            try files.createDirectory(at: self.base.appendingPathComponent(folder), withIntermediateDirectories: true)
        }
        let location = self.base.appendingPathComponent("journal/workspace.sqlite").path
        guard sqlite3_open_v2(location, &database, SQLITE_OPEN_CREATE | SQLITE_OPEN_READWRITE | SQLITE_OPEN_FULLMUTEX, nil) == SQLITE_OK else {
            throw WorkspaceFailure.invalid("Local journal could not be opened. Existing files are preserved.")
        }
        sqlite3_busy_timeout(database, 3000)
        try execute("PRAGMA journal_mode=WAL")
        try execute("PRAGMA synchronous=FULL")
        let version = Int(try rows("PRAGMA user_version").first?["user_version"] ?? "0") ?? 0
        guard version <= 1 else { throw WorkspaceFailure.invalid("This local journal needs a newer Loom app. Existing notes and edits are preserved.") }
        try execute("CREATE TABLE IF NOT EXISTS operations(id TEXT PRIMARY KEY, request TEXT NOT NULL, kind TEXT NOT NULL, path TEXT NOT NULL, target TEXT NOT NULL, before_revision TEXT NOT NULL, after_revision TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL)")
        try execute("CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL)")
        try execute("PRAGMA user_version=1")
        try recover()
        if try rows("SELECT value FROM settings WHERE key='initialized'").isEmpty {
            for folder in ["Notes", "Documents"] where !files.fileExists(atPath: working.appendingPathComponent(folder).path) {
                try files.createDirectory(at: working.appendingPathComponent(folder), withIntermediateDirectories: false)
            }
            try execute("INSERT INTO settings VALUES('initialized','1')")
        }
    }

    deinit { sqlite3_close(database) }

    private func execute(_ sql: String, _ parameters: [String] = []) throws {
        _ = try rows(sql, parameters)
    }

    private func rows(_ sql: String, _ parameters: [String] = []) throws -> [[String: String]] {
        var statement: OpaquePointer?
        guard sqlite3_prepare_v2(database, sql, -1, &statement, nil) == SQLITE_OK else { throw WorkspaceFailure.invalid("Local journal statement failed.") }
        defer { sqlite3_finalize(statement) }
        let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)
        for (index, value) in parameters.enumerated() {
            guard sqlite3_bind_text(statement, Int32(index + 1), value, -1, transient) == SQLITE_OK else { throw WorkspaceFailure.invalid("Local journal value could not be saved.") }
        }
        var output: [[String: String]] = []
        while true {
            let state = sqlite3_step(statement)
            if state == SQLITE_DONE { return output }
            guard state == SQLITE_ROW else { throw WorkspaceFailure.invalid("Local journal is unavailable. No saved work was discarded.") }
            var row: [String: String] = [:]
            for index in 0..<sqlite3_column_count(statement) {
                let name = String(cString: sqlite3_column_name(statement, index))
                if let value = sqlite3_column_text(statement, index) { row[name] = String(cString: value) }
            }
            output.append(row)
        }
    }

    private func hash(_ bytes: Data) -> String { SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined() }
    private func now() -> String { ISO8601DateFormatter().string(from: Date()) }

    public func validateRoot(_ value: String) throws {
        guard value == rootRef else { throw WorkspaceFailure.invalid("This workspace is not connected to that root.") }
    }

    public func url(_ path: String, allowEmpty: Bool = false) throws -> URL {
        guard path.utf8.count <= 4096, !path.hasPrefix("/"), !path.contains("\\"), !path.unicodeScalars.contains(where: { $0.value < 32 }) else { throw WorkspaceFailure.invalid("Invalid workspace path.") }
        if path.isEmpty && allowEmpty { return working }
        let parts = path.components(separatedBy: "/")
        guard parts.count <= 64, parts.allSatisfy({ !$0.isEmpty && $0 != "." && $0 != ".." && !$0.hasPrefix(".loom-") && $0.utf8.count <= 255 }) else { throw WorkspaceFailure.invalid("Choose a valid relative file path.") }
        var result = working
        for part in parts {
            result.appendPathComponent(part)
            let attributes = try? files.attributesOfItem(atPath: result.path)
            if attributes?[.type] as? FileAttributeType == .typeSymbolicLink { throw WorkspaceFailure.invalid("Symbolic links are not followed by the local workspace.") }
        }
        return result
    }

    private func exists(_ url: URL) -> Bool { files.fileExists(atPath: url.path) }

    private func revision(_ url: URL) throws -> String {
        guard exists(url) else { return "absent" }
        let values = try url.resourceValues(forKeys: [.isDirectoryKey, .fileSizeKey, .contentModificationDateKey])
        if values.isDirectory == true {
            let children = try files.contentsOfDirectory(atPath: url.path).sorted().joined(separator: "\n")
            return "dir-" + hash(Data(children.utf8))
        }
        if (values.fileSize ?? 0) <= maxTextBytes { return hash(try Data(contentsOf: url)) }
        return "file-\(values.fileSize ?? 0)-\(values.contentModificationDate?.timeIntervalSince1970 ?? 0)"
    }

    public func entry(_ path: String, includeRevision: Bool = true) throws -> [String: Any] {
        let location = try url(path)
        let values = try location.resourceValues(forKeys: [.isDirectoryKey, .isRegularFileKey, .fileSizeKey, .contentModificationDateKey])
        guard values.isDirectory == true || values.isRegularFile == true else { throw WorkspaceFailure.invalid("This entry is not a regular file or folder.") }
        return ["root": rootRef, "path": path, "name": location.lastPathComponent,
                "kind": values.isDirectory == true ? "directory" : "file", "size": values.fileSize ?? 0,
                "modified_at": ISO8601DateFormatter().string(from: values.contentModificationDate ?? Date()),
                "revision": includeRevision ? try revision(location) : "", "availability": "local", "writable": true]
    }

    public func list(_ path: String) throws -> [String: Any] {
        let location = try url(path, allowEmpty: true)
        let children = try files.contentsOfDirectory(at: location, includingPropertiesForKeys: [.isDirectoryKey], options: [.skipsHiddenFiles])
        guard children.count <= 10000 else { throw WorkspaceFailure.invalid("This local folder needs paginated browsing before it can be displayed.") }
        let entries = try children.map { try entry(path.isEmpty ? $0.lastPathComponent : path + "/" + $0.lastPathComponent, includeRevision: false) }.sorted {
            let left = $0["kind"] as? String == "directory", right = $1["kind"] as? String == "directory"
            if left != right { return left }
            return ($0["name"] as! String).localizedStandardCompare($1["name"] as! String) == .orderedAscending
        }
        return ["entries": entries, "complete": true]
    }

    public func read(_ path: String) throws -> [String: Any] {
        let location = try url(path)
        var result = try entry(path)
        guard result["kind"] as? String == "file", (result["size"] as? Int ?? 0) <= maxTextBytes else { throw WorkspaceFailure.invalid("Open this file in its viewer; it is not a small text note.") }
        let bytes = try Data(contentsOf: location)
        guard let text = String(data: bytes, encoding: .utf8), !text.contains("\0") else { throw WorkspaceFailure.invalid("This file is not UTF-8 text. Its original bytes are unchanged.") }
        result["text"] = text; result["durability"] = "device"; result["source_state"] = "local_only"
        return result
    }

    private func durableWrite(_ bytes: Data, to destination: URL) throws {
        let temporary = destination.deletingLastPathComponent().appendingPathComponent(".loom-write-" + UUID().uuidString)
        guard files.createFile(atPath: temporary.path, contents: nil) else { throw WorkspaceFailure.invalid("Could not reserve local save space.") }
        let handle = try FileHandle(forWritingTo: temporary)
        do { try handle.write(contentsOf: bytes); try handle.synchronize(); try handle.close() }
        catch { try? handle.close(); throw error }
        let result = temporary.path.withCString { source in destination.path.withCString { target in rename(source, target) } }
        guard result == 0 else { throw WorkspaceFailure.invalid("Atomic local save failed. The staged bytes are preserved.") }
        let parent = open(destination.deletingLastPathComponent().path, O_RDONLY)
        if parent >= 0 { defer { close(parent) }; guard fsync(parent) == 0 else { throw WorkspaceFailure.invalid("The local save needs a filesystem retry; staged data is preserved.") } }
    }

    private func verifyDestination(_ path: String) throws {
        let destination = try url(path)
        guard !exists(destination) else { throw WorkspaceFailure.invalid("A file or folder already uses that name. Nothing was replaced.") }
        let parent = destination.deletingLastPathComponent()
        guard try parent.resourceValues(forKeys: [.isDirectoryKey]).isDirectory == true else { throw WorkspaceFailure.invalid("Choose an existing destination folder.") }
        let names = try files.contentsOfDirectory(atPath: parent.path)
        if names.contains(where: { $0.precomposedStringWithCanonicalMapping.lowercased() == destination.lastPathComponent.precomposedStringWithCanonicalMapping.lowercased() }) {
            throw WorkspaceFailure.invalid("That name collides with another local filename.")
        }
    }

    private func operation(_ id: String, kind: String, path: String, target: String = "", before: String, after: String, request: String, payload: Data? = nil) throws {
        guard UUID(uuidString: id) != nil else { throw WorkspaceFailure.invalid("Invalid saved-operation identity.") }
        if let old = try rows("SELECT * FROM operations WHERE id=?", [id]).first {
            guard old["request"] == request, old["kind"] == kind, old["path"] == path, old["target"] == target else { throw WorkspaceFailure.invalid("That operation ID belongs to a different request.") }
            if old["state"] == "held" { throw WorkspaceFailure.invalid("This saved operation needs review; its payload is retained.") }
            if old["state"] != "applied" { try apply(old) }
            return
        }
        if let bytes = payload { try durableWrite(bytes, to: base.appendingPathComponent("payloads/" + id)) }
        try execute("INSERT INTO operations VALUES(?,?,?,?,?,?,?,'prepared',?)", [id, request, kind, path, target, before, after, now()])
        guard let row = try rows("SELECT * FROM operations WHERE id=?", [id]).first else { throw WorkspaceFailure.invalid("Saved operation is missing.") }
        try apply(row)
    }

    private func apply(_ row: [String: String]) throws {
        let id = row["id"]!, kind = row["kind"]!, path = row["path"]!, destination = row["target"]!
        let source = try url(path), current = try revision(source)
        if kind == "save" || kind == "create" {
            if current != row["after_revision"] {
                guard current == row["before_revision"] else { try hold(id); throw WorkspaceFailure.invalid("The local file changed. Both the current bytes and saved edit are preserved.") }
                let bytes = try Data(contentsOf: base.appendingPathComponent("payloads/" + id))
                guard hash(bytes) == row["after_revision"] else { try hold(id); throw WorkspaceFailure.invalid("Saved payload verification failed; no current file was overwritten.") }
                try durableWrite(bytes, to: source)
            }
        } else if kind == "mkdir" {
            if !exists(source) { try files.createDirectory(at: source, withIntermediateDirectories: false) }
            guard try source.resourceValues(forKeys: [.isDirectoryKey]).isDirectory == true else { try hold(id); throw WorkspaceFailure.invalid("Folder creation collides with another file.") }
        } else {
            let target: URL
            if kind == "remove" { target = base.appendingPathComponent("recovery/" + id) }
            else { target = try url(destination) }
            if !exists(source) && exists(target) {
                guard try revision(target) == row["before_revision"] else { try hold(id); throw WorkspaceFailure.invalid("Interrupted move needs review; neither copy was replaced.") }
            } else {
                guard current == row["before_revision"], !exists(target) else { try hold(id); throw WorkspaceFailure.invalid("The source or destination changed. Nothing was replaced.") }
                try files.moveItem(at: source, to: target)
            }
        }
        try execute("UPDATE operations SET state='applied' WHERE id=?", [id])
    }

    private func hold(_ id: String) throws { try execute("UPDATE operations SET state='held' WHERE id=?", [id]) }

    private func recover() throws {
        for row in try rows("SELECT * FROM operations WHERE state='prepared' ORDER BY rowid") {
            do { try apply(row) } catch { try hold(row["id"]!) }
        }
    }

    public func create(_ path: String, directory: Bool, text: String, id: String) throws -> [String: Any] {
        let bytes = Data(text.utf8)
        guard bytes.count <= maxTextBytes else { throw WorkspaceFailure.invalid("This text file exceeds the editable size limit.") }
        let request = hash(Data((directory ? "directory" : text).utf8))
        if try rows("SELECT id FROM operations WHERE id=?", [id]).isEmpty { try verifyDestination(path) }
        try operation(id, kind: directory ? "mkdir" : "create", path: path, before: "absent", after: hash(bytes), request: request, payload: directory ? nil : bytes)
        return try entry(path)
    }

    public func save(_ path: String, text: String, expected: String, id: String) throws -> [String: Any] {
        let bytes = Data(text.utf8)
        guard bytes.count <= maxTextBytes else { throw WorkspaceFailure.refusedEdit("This text exceeds the local editing limit. Your current file is unchanged.") }
        let request = hash(Data((expected + "\0" + text).utf8))
        try operation(id, kind: "save", path: path, before: expected, after: hash(bytes), request: request, payload: bytes)
        var result = try entry(path)
        result["revision"] = hash(bytes); result["text"] = text; result["size"] = bytes.count
        result["durability"] = "device"; result["source_state"] = "local_only"; result["operation_id"] = id
        return result
    }

    public func move(_ path: String, to target: String, expected: String, id: String) throws -> [String: Any] {
        guard target != path, !target.hasPrefix(path + "/") else { throw WorkspaceFailure.invalid("Choose a different destination outside this folder.") }
        if try rows("SELECT id FROM operations WHERE id=?", [id]).isEmpty { try verifyDestination(target) }
        try operation(id, kind: "move", path: path, target: target, before: expected, after: expected, request: hash(Data((expected + "\0" + target).utf8)))
        return try entry(target)
    }

    public func remove(_ path: String, expected: String, id: String) throws -> [String: Any] {
        try operation(id, kind: "remove", path: path, before: expected, after: "absent", request: expected)
        return ["operation_id": id, "recovery_id": id]
    }

    public func recoveryEntries() throws -> [[String: String]] {
        try rows("SELECT id,path,created_at FROM operations WHERE kind='remove' AND state='applied' ORDER BY rowid DESC").filter { exists(base.appendingPathComponent("recovery/" + $0["id"]!)) }
    }

    public func restore(_ id: String) throws -> [String: Any] {
        guard let row = try rows("SELECT * FROM operations WHERE id=? AND kind='remove' AND state='applied'", [id]).first else { throw WorkspaceFailure.invalid("This recovery item is not available.") }
        let path = row["path"]!; try verifyDestination(path)
        try files.moveItem(at: base.appendingPathComponent("recovery/" + id), to: url(path))
        return try entry(path)
    }

    public func session() throws -> [String: Any] {
        guard let text = try rows("SELECT value FROM settings WHERE key='session'").first?["value"], let bytes = text.data(using: .utf8) else { return [:] }
        return (try? JSONSerialization.jsonObject(with: bytes) as? [String: Any]) ?? [:]
    }

    public func saveSession(_ value: [String: Any]) throws {
        let bytes = try JSONSerialization.data(withJSONObject: value, options: [.sortedKeys])
        guard bytes.count < 512 * 1024, let text = String(data: bytes, encoding: .utf8) else { throw WorkspaceFailure.invalid("Session is too large to save.") }
        try execute("INSERT INTO settings VALUES('session',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", [text])
    }

    public func search(_ query: String, contents: Bool, folder: String = "") throws -> [String: Any] {
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !needle.isEmpty else { return ["items": [], "complete": true] }
        guard needle.count <= 200 else { throw WorkspaceFailure.invalid("Use a shorter search.") }
        var items: [[String: Any]] = [], count = 0, bytes = 0, complete = true
        let keys: [URLResourceKey] = contents ? [.isDirectoryKey, .isRegularFileKey, .isSymbolicLinkKey, .fileSizeKey] : [.isDirectoryKey, .isSymbolicLinkKey]
        let directory = try url(folder,allowEmpty:true)
        let parentParts = working.resolvingSymlinksInPath().standardizedFileURL.pathComponents
        guard try directory.resourceValues(forKeys:[.isDirectoryKey]).isDirectory == true,
              let iterator = files.enumerator(at:directory, includingPropertiesForKeys:keys, options:[.skipsHiddenFiles],
                errorHandler:{ _,_ in complete = false; return true }) else {
            return ["items": [], "complete": false, "origin": "device"]
        }
        for case let location as URL in iterator {
            count += 1
            if count > 5000 || bytes > 8 * 1024 * 1024 || items.count >= 50 { complete = false; break }
            let nameMatches = location.lastPathComponent.localizedCaseInsensitiveContains(needle)
            let values = try location.resourceValues(forKeys:Set(keys))
            if values.isSymbolicLink == true { iterator.skipDescendants(); continue }
            if values.isDirectory == true || (!contents && !nameMatches) { continue }
            let fileParts = location.resolvingSymlinksInPath().standardizedFileURL.pathComponents
            guard fileParts.starts(with: parentParts) else { throw WorkspaceFailure.invalid("Search encountered a file outside the local working root.") }
            let path = fileParts.dropFirst(parentParts.count).joined(separator: "/")
            var match = nameMatches
            if contents {
                guard values.isRegularFile == true else { continue }
                guard let size = values.fileSize, size < maxTextBytes, bytes + size <= 8 * 1024 * 1024 else { complete = false; continue }
                let raw = try Data(contentsOf: location); bytes += raw.count
                match = String(data: raw, encoding: .utf8)?.localizedCaseInsensitiveContains(needle) == true
            }
            if match, try location.resourceValues(forKeys:[.isRegularFileKey]).isRegularFile == true {
                let file = try entry(path)
                if file["kind"] as? String == "file" { items.append(file) }
            }
        }
        return ["items": items, "complete": complete, "origin": "device"]
    }

    public func status() throws -> [String: Any] {
        ["connection": "not_paired", "source_state": "local_only", "held": try rows("SELECT id,path,kind FROM operations WHERE state='held'"), "recoveries": try recoveryEntries(), "root": rootRef]
    }

    public func importFile(_ source: URL, folder: String) throws -> [String: Any] {
        let parent = try url(folder, allowEmpty: true)
        let name = source.lastPathComponent
        guard !name.isEmpty, !name.hasPrefix(".") else { throw WorkspaceFailure.invalid("Choose a visible regular file.") }
        let attributes = try source.resourceValues(forKeys: [.isRegularFileKey, .fileSizeKey, .isSymbolicLinkKey])
        guard attributes.isRegularFile == true, attributes.isSymbolicLink != true, (attributes.fileSize ?? 0) <= 64 * 1024 * 1024 else { throw WorkspaceFailure.invalid("Choose a regular attachment up to 64 MiB for this first client.") }
        var target = parent.appendingPathComponent(name), index = 1
        while exists(target) {
            index += 1
            let stem = source.deletingPathExtension().lastPathComponent, suffix = source.pathExtension
            target = parent.appendingPathComponent(stem + " \(index)" + (suffix.isEmpty ? "" : "." + suffix))
        }
        let relative = folder.isEmpty ? target.lastPathComponent : folder + "/" + target.lastPathComponent
        try verifyDestination(relative)
        let staging = base.appendingPathComponent("payloads/import-" + UUID().uuidString)
        try files.copyItem(at: source, to: staging)
        let handle = try FileHandle(forWritingTo: staging); try handle.synchronize(); try handle.close()
        try files.moveItem(at: staging, to: target)
        return try entry(relative)
    }
}
