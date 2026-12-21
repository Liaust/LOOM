import Foundation
import CoreFoundation
import CryptoKit
import Darwin
import SQLite3

/// Native actor-owned remote journal. Existing device-drafts storage is never
/// migrated, cleared or treated as a replica by this separate additive store.
public final class RemoteStore {
    public let base: URL
    public let identity: String
    private let files = FileManager.default
    private var database: OpaquePointer?

    public init(base: URL, identity: String) throws {
        self.base = base.resolvingSymlinksInPath().standardizedFileURL
        self.identity = identity
        for path in ["journal", "payloads", "replicas", "recovery/main"] {
            try files.createDirectory(at: self.base.appendingPathComponent(path), withIntermediateDirectories: true)
        }
        guard sqlite3_open_v2(self.base.appendingPathComponent("journal/remote.sqlite").path, &database, SQLITE_OPEN_CREATE | SQLITE_OPEN_READWRITE | SQLITE_OPEN_FULLMUTEX, nil) == SQLITE_OK else { throw WorkspaceFailure.invalid("The Main edit journal could not be opened. Local files are preserved.") }
        sqlite3_busy_timeout(database, 3000)
        try sql("PRAGMA journal_mode=WAL"); try sql("PRAGMA synchronous=FULL")
        guard Int(try rows("PRAGMA user_version").first?["user_version"] ?? "0") ?? 0 <= 1 else { throw WorkspaceFailure.invalid("This remote journal needs a newer Loom app.") }
        try sql("CREATE TABLE IF NOT EXISTS remote_files(identity TEXT NOT NULL,root TEXT NOT NULL,path TEXT NOT NULL,snapshot TEXT NOT NULL,revision TEXT NOT NULL,PRIMARY KEY(identity,root,path))")
        try sql("CREATE TABLE IF NOT EXISTS remote_ops(id TEXT PRIMARY KEY,identity TEXT NOT NULL,root TEXT NOT NULL,path TEXT NOT NULL,kind TEXT NOT NULL,target TEXT NOT NULL,text TEXT NOT NULL,directory TEXT NOT NULL,expected TEXT NOT NULL,state TEXT NOT NULL,request TEXT NOT NULL DEFAULT '',receipt TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',created_at TEXT NOT NULL)")
        try sql("CREATE INDEX IF NOT EXISTS remote_ops_resource ON remote_ops(identity,root,path,state)")
        try sql("CREATE TABLE IF NOT EXISTS remote_pages(identity TEXT NOT NULL,root TEXT NOT NULL,path TEXT NOT NULL,cursor TEXT NOT NULL,value TEXT NOT NULL,PRIMARY KEY(identity,root,path,cursor))")
        try sql("CREATE TABLE IF NOT EXISTS work_pages(identity TEXT NOT NULL,key TEXT NOT NULL,value TEXT NOT NULL,PRIMARY KEY(identity,key))")
        try sql("CREATE TABLE IF NOT EXISTS work_pending(identity TEXT NOT NULL,id TEXT NOT NULL,task TEXT NOT NULL,path TEXT NOT NULL,method TEXT NOT NULL,body TEXT NOT NULL,state TEXT NOT NULL,message TEXT NOT NULL,PRIMARY KEY(identity,id),UNIQUE(identity,path))")
        try sql("CREATE TABLE IF NOT EXISTS remote_watch_positions(identity TEXT NOT NULL,root TEXT NOT NULL,collection TEXT NOT NULL,folder TEXT NOT NULL,cursor TEXT NOT NULL,PRIMARY KEY(identity,root,collection,folder))")
        try sql("CREATE TABLE IF NOT EXISTS remote_entries(identity TEXT NOT NULL,root TEXT NOT NULL,path TEXT NOT NULL,value TEXT NOT NULL,PRIMARY KEY(identity,root,path))")
        try sql("CREATE TABLE IF NOT EXISTS remote_tree_placement(id TEXT PRIMARY KEY, source_identity TEXT NOT NULL)")
        try sql("CREATE INDEX IF NOT EXISTS remote_tree_local ON remote_ops(identity) WHERE kind='rename' AND directory='1' AND state IN ('placement_pending','placement_held')")
        try sql("CREATE TABLE IF NOT EXISTS remote_note_placement(id TEXT PRIMARY KEY, witness TEXT NOT NULL)")
        try sql("CREATE INDEX IF NOT EXISTS remote_note_local ON remote_ops(identity) WHERE state IN ('placement_pending','placement_held')")
        try sql("CREATE TABLE IF NOT EXISTS remote_inbox(identity TEXT NOT NULL,id TEXT NOT NULL,value TEXT NOT NULL,PRIMARY KEY(identity,id))")
        try sql("PRAGMA user_version=1")
        for row in try rows("SELECT * FROM remote_ops WHERE identity=? AND state='prepared' ORDER BY rowid", [identity]) {
            do { try materialize(row); try queueMaterialized(row) }
            catch { try state(row["id"]!, "held", error: "Interrupted local placement needs review. All saved bytes are retained.") }
        }
        for row in try allPending() where row["kind"] == "rename" && row["state"] == "held" {
            _ = try resolveUnchangedMove(row["id"]!)
        }
        try recoverTreePlacements()
        try recoverNotePlacements()
    }
    deinit { sqlite3_close(database) }

    private func rows(_ statement: String, _ values: [String] = []) throws -> [[String: String]] {
        var prepared: OpaquePointer?
        guard sqlite3_prepare_v2(database, statement, -1, &prepared, nil) == SQLITE_OK else { throw WorkspaceFailure.invalid("The Main journal statement failed.") }
        defer { sqlite3_finalize(prepared) }
        let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)
        for (index, value) in values.enumerated() {
            guard sqlite3_bind_text(prepared, Int32(index + 1), value, -1, transient) == SQLITE_OK else { throw WorkspaceFailure.invalid("The Main journal value could not be saved.") }
        }
        var result: [[String: String]] = []
        while true {
            let status = sqlite3_step(prepared)
            if status == SQLITE_DONE { return result }
            guard status == SQLITE_ROW else { throw WorkspaceFailure.invalid("The Main journal is unavailable. Saved edits are preserved.") }
            var row: [String: String] = [:]
            for index in 0..<sqlite3_column_count(prepared) {
                if let value = sqlite3_column_text(prepared, index) { row[String(cString: sqlite3_column_name(prepared, index))] = String(cString: value) }
            }
            result.append(row)
        }
    }
    private func sql(_ statement: String, _ values: [String] = []) throws { _ = try rows(statement, values) }
    public static func hash(_ data: Data) -> String { SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined() }
    public static func json(_ value: Any) throws -> String { String(decoding: try JSONSerialization.data(withJSONObject: value, options: [.sortedKeys]), as: UTF8.self) }
    public static func object(_ value: String) throws -> [String: Any] {
        guard let result = try JSONSerialization.jsonObject(with: Data(value.utf8)) as? [String: Any] else { throw WorkspaceFailure.invalid("The saved remote record is invalid.") }
        return result
    }
    public func inboxRecord(_ id: String) throws -> [String:Any]? {
        guard let value = try rows("SELECT value FROM remote_inbox WHERE identity=? AND id=?", [identity,id]).first?["value"] else { return nil }
        return try Self.object(value)
    }

    public func saveInbox(_ id: String, _ value: [String:Any]) throws {
        try sql("INSERT OR REPLACE INTO remote_inbox(identity,id,value) VALUES(?,?,?)", [identity,id,try Self.json(value)])
    }

    public func queueInbox(_ id: String, _ value: [String:Any], draft: [String:Any], taskSheet: Bool = false) throws {
        try sql("SAVEPOINT inbox_queue")
        do {
            try saveInbox(id,value)
            try saveInbox(taskSheet ? "draft:task" : "draft",draft)
            try sql("RELEASE inbox_queue")
        } catch {
            try? sql("ROLLBACK TO inbox_queue")
            try? sql("RELEASE inbox_queue")
            throw error
        }
    }

    public func pendingInbox() throws -> [[String:Any]] {
        try rows("SELECT value FROM remote_inbox WHERE identity=? AND length(id)=36 ORDER BY rowid", [identity]).map {
            try Self.object($0["value"] ?? "")
        }
    }

    public func acceptInboxShare(_ id: String, draft: [String:Any]) throws {
        try sql("SAVEPOINT inbox_share")
        do {
            try saveInbox("draft",draft)
            try saveInbox("share:"+id,["accepted":true])
            try sql("RELEASE inbox_share")
        } catch {
            try? sql("ROLLBACK TO inbox_share")
            try? sql("RELEASE inbox_share")
            throw error
        }
    }

    public func finishInbox(_ id: String) throws {
        try sql("DELETE FROM remote_inbox WHERE identity=? AND id=?", [identity,id])
    }

    // The device identity includes both the Main endpoint and pairing ID.
    // Only successful reads are cached. Pending writes are never evicted.
    public func cacheWork(_ key: String, data: [String:Any]) throws {
        let json = try Self.json(data)
        guard json.utf8.count <= 512 * 1024 else { return }
        try sql("INSERT OR REPLACE INTO work_pages(identity,key,value) VALUES(?,?,?)", [identity,key,json])
        try sql("DELETE FROM work_pages WHERE identity=? AND rowid NOT IN (SELECT rowid FROM work_pages WHERE identity=? ORDER BY rowid DESC LIMIT 48)", [identity,identity])
    }
    public func cachedWork(_ key: String) throws -> [String:Any]? {
        guard let value = try rows("SELECT value FROM work_pages WHERE identity=? AND key=?", [identity,key]).first?["value"] else { return nil }
        return try Self.object(value)
    }
    public func clearWorkCache() throws {
        try sql("DELETE FROM work_pages WHERE identity=?", [identity])
    }

    public func queueWork(_ path: String, method: String, body: [String:Any]) throws {
        let parts = path.components(separatedBy:"/")
        guard parts.count >= 2, parts[0] == "tasks",
              parts[1].range(of:"^T[1-9][0-9]{0,18}$", options:.regularExpression) != nil,
              let id = body["request_id"] as? String, UUID(uuidString:id) != nil else {
            throw WorkspaceFailure.invalid("Invalid task reference or change ID.")
        }
        let task = parts[1]
        if method == "PATCH", parts.count == 2, let status = body["status"] as? String,
           ["done","open"].contains(status), let version = body["if_version"] as? Int, version > 0, body.count == 3 {
            // An exact version keeps a stale completion from overwriting a newer edit.
        } else if method == "POST", parts.count == 3, parts[2] == "notes", body["kind"] as? String == "answer",
                  let question = body["question_id"] as? String, question.range(of:"^Q[1-9][0-9]{0,18}$", options:.regularExpression) != nil,
                  let text = body["text"] as? String, !text.trimmingCharacters(in:.whitespacesAndNewlines).isEmpty,
                  text.utf16.count <= 8000, body.count == 4 {
            // Main checks the exact outstanding question, not just its task ID.
        } else { throw WorkspaceFailure.invalid("Only replies and completion changes can be sent from this iPhone.") }
        let value = try Self.json(body)
        if let prior = try rows("SELECT path,body FROM work_pending WHERE identity=? AND (id=? OR path=?)",[identity,id,path]).first {
            guard prior["path"] == path, prior["body"] == value else { throw WorkspaceFailure.invalid("Review the pending change to this task first.") }
            return
        }
        try sql("INSERT INTO work_pending(identity,id,task,path,method,body,state,message) VALUES(?,?,?,?,?,?,'queued','')", [identity,id,task,path,method,value])
    }

    public func workPending() throws -> [[String:String]] {
        try rows("SELECT id,task,path,method,body,state,message FROM work_pending WHERE identity=? ORDER BY rowid", [identity])
    }
    public func holdWork(_ id: String, message: String) throws {
        try sql("UPDATE work_pending SET state='held',message=? WHERE identity=? AND id=?", [message,identity,id])
    }
    public func finishWork(_ id: String, held: Bool = false) throws {
        try sql("DELETE FROM work_pending WHERE identity=? AND id=? AND state=?", [identity,id,held ? "held" : "queued"])
    }

    public static func validPath(_ path: String, empty: Bool = false) -> Bool {
        if path.isEmpty { return empty }
        return path.utf8.count <= 4096 && !path.hasPrefix("/") && !path.contains("\\") && path.precomposedStringWithCanonicalMapping == path && !path.unicodeScalars.contains(where: { $0.value < 32 || $0.value == 127 }) && path.components(separatedBy: "/").allSatisfy { !$0.isEmpty && $0 != "." && $0 != ".." && $0.utf8.count <= 255 }
    }

    public static func validateMove(from: String, to: String) throws {
        guard validPath(from), validPath(to) else { throw WorkspaceFailure.invalid("Choose an exact relative destination path.") }
        let locale = Locale(identifier:"en_US_POSIX")
        guard from.precomposedStringWithCanonicalMapping.folding(options:.caseInsensitive,locale:locale) != to.precomposedStringWithCanonicalMapping.folding(options:.caseInsensitive,locale:locale) else {
            throw WorkspaceFailure.invalid("The file is already at this path. Choose a different destination, not only different letter casing.")
        }
    }

    @discardableResult public func resolveUnchangedMove(_ id: String) throws -> Bool {
        // Main's exact guard precedes displacement. Do not generalise this to
        // other holds, case-only aliases or uncertain/accepted path operations.
        guard let row = try operation(id), row["kind"] == "rename", row["state"] == "held", row["directory"] == "0",
              row["path"] == row["target"], let rawRequest = row["request"], let request = try? Self.object(rawRequest),
              let rawReceipt = row["receipt"], let receipt = try? Self.object(rawReceipt),
              request["kind"] as? String == "rename", request["root"] as? String == row["root"],
              request["path"] as? String == row["path"], request["target"] as? String == row["target"],
              let operationID = request["operation_id"] as? String, !operationID.isEmpty,
              receipt["operation_id"] as? String == operationID, receipt["root"] as? String == row["root"],
              receipt["state"] as? String == "held", receipt["reason"] as? String == "rename requires a distinct non-alias destination"
        else { return false }
        try state(id,"resolved",error:"No path change: Main rejected moving this file to itself. Original request and rejection retained; not accepted.")
        return true
    }

    public func fileURL(root: String, path: String) throws -> URL {
        guard !root.isEmpty, root.utf8.count <= 160, Self.validPath(path) else { throw WorkspaceFailure.invalid("Use an exact remote root and normalized relative path.") }
        var location = base.appendingPathComponent("replicas/" + Self.hash(Data(identity.utf8)) + "/" + Self.hash(Data(root.utf8)))
        for component in path.components(separatedBy: "/") {
            location.appendPathComponent(component)
            if (try? files.attributesOfItem(atPath: location.path)[.type] as? FileAttributeType) == .typeSymbolicLink { throw WorkspaceFailure.invalid("A local replica path contains a symbolic link.") }
        }
        return location
    }
    private func prepareParent(_ location: URL) throws {
        let parent = location.deletingLastPathComponent()
        try files.createDirectory(at: parent, withIntermediateDirectories: true)
        let names = try files.contentsOfDirectory(atPath: parent.path)
        if names.contains(where: { $0 != location.lastPathComponent && $0.precomposedStringWithCanonicalMapping.lowercased() == location.lastPathComponent.precomposedStringWithCanonicalMapping.lowercased() }) { throw WorkspaceFailure.invalid("Two remote names collide on this device. No file was replaced.") }
    }
    private func write(_ bytes: Data, _ location: URL) throws {
        try prepareParent(location)
        let staged = location.deletingLastPathComponent().appendingPathComponent(".loom-write-" + UUID().uuidString)
        guard files.createFile(atPath: staged.path, contents: nil, attributes: [.posixPermissions: 0o600]) else { throw WorkspaceFailure.invalid("Unable to reserve native save space.") }
        let handle = try FileHandle(forWritingTo: staged)
        do { try handle.write(contentsOf: bytes); try handle.synchronize(); try handle.close() } catch { try? handle.close(); throw error }
        guard staged.path.withCString({ from in location.path.withCString { to in rename(from, to) } }) == 0 else { throw WorkspaceFailure.invalid("The staged native save could not be placed. Its bytes are preserved.") }
        let descriptor = open(location.deletingLastPathComponent().path, O_RDONLY)
        if descriptor >= 0 { defer { close(descriptor) }; guard fsync(descriptor) == 0 else { throw WorkspaceFailure.invalid("The native save needs a filesystem retry.") } }
    }
    public func snapshot(root: String, path: String) throws -> [String: Any]? {
        guard let row = try rows("SELECT snapshot FROM remote_files WHERE identity=? AND root=? AND path=?", [identity,root,path]).first else { return nil }
        return try Self.object(row["snapshot"]!)
    }
    public func pending(root: String, path: String) throws -> [[String: String]] {
        try rows("SELECT * FROM remote_ops WHERE identity=? AND root=? AND path=? AND state NOT IN ('accepted','resolved') ORDER BY rowid", [identity,root,path])
    }
    public func allPending() throws -> [[String: String]] {
        try rows("SELECT id,root,path,kind,target,directory,state,error FROM remote_ops WHERE identity=? AND state NOT IN ('accepted','resolved') ORDER BY rowid", [identity])
    }
    public func pathMutation(root: String,path: String,excluding: Set<String> = []) throws -> Bool {
        if try notePlacementBlocks(root: root, path: path) { return true }
        return try allPending().contains { row in
            guard row["root"] == root, !excluding.contains(row["id"] ?? ""), ["rename","delete"].contains(row["kind"] ?? "") else { return false }
            if row["kind"] == "rename", row["directory"] == "1" {
                return Self.treeMove(row, overlaps: [path])
            }
            return [row["path"], row["target"]].compactMap { $0 }.contains { !$0.isEmpty && (path == $0 || path.hasPrefix($0 + "/")) }
        }
    }
    public func sourceState(root: String, path: String) throws -> String {
        let pending = try pending(root: root, path: path)
        if pending.contains(where: { $0["state"] == "conflict" }) { return "conflict" }
        if pending.contains(where: { ["held","placement_held"].contains($0["state"] ?? "") }) { return "held" }
        return pending.isEmpty ? "accepted" : "queued"
    }
    private func readDownloadedText(_ location: URL) throws -> (text: String, bytes: Data) {
        let bytes = try Data(contentsOf: location)
        guard bytes.count <= 512 * 1024, let text = String(data: bytes, encoding: .utf8), !text.contains("\0") else { throw WorkspaceFailure.invalid("This remote file is not a small editable UTF-8 note.") }
        return (text,bytes)
    }
    public func read(root: String, path: String) throws -> [String: Any] {
        let location = try fileURL(root: root, path: path)
        let (text,bytes) = try readDownloadedText(location)
        return ["root":root,"path":path,"name":location.lastPathComponent,"kind":"file","text":text,"revision":Self.hash(bytes),"size":bytes.count,"availability":"local","durability":"device","source_state":try sourceState(root: root,path: path),"writable":true]
    }
    public func refresh(_ note: [String: Any]) throws -> Bool {
        guard let root = note["root"] as? String, let path = note["path"] as? String, let text = note["text"] as? String, let exists = note["exists"] as? Bool, let file = note["file"] as? [String:Any], file["file_id"] is String, note["base_id"] is String else { throw WorkspaceFailure.invalid("Main returned an incomplete note binding.") }
        guard try pending(root:root,path:path).isEmpty, try !notePlacementBlocks(root: root, path: path) else { return false }
        let location = try fileURL(root:root,path:path), bytes = Data(text.utf8)
        guard bytes.count <= 512 * 1024 else { throw WorkspaceFailure.invalid("This note exceeds the mobile editable limit; its original is unchanged.") }
        let old = try rows("SELECT revision,snapshot FROM remote_files WHERE identity=? AND root=? AND path=?", [identity,root,path]).first
        if let old, files.fileExists(atPath:location.path), Self.hash(try Data(contentsOf:location)) != old["revision"] { throw WorkspaceFailure.invalid("The downloaded note changed outside its saved journal. Both versions need review.") }
        let currentExists = files.fileExists(atPath:location.path)
        let changed = exists != currentExists || exists && (old?["revision"] != Self.hash(bytes))
        if exists {
            if changed { try write(bytes,location) }
        } else if files.fileExists(atPath:location.path) {
            let recovery = base.appendingPathComponent("recovery/main/external-" + UUID().uuidString + "/" + location.lastPathComponent)
            try prepareParent(recovery); try files.moveItem(at:location,to:recovery)
        }
        try sql("INSERT INTO remote_files VALUES(?,?,?,?,?) ON CONFLICT(identity,root,path) DO UPDATE SET snapshot=excluded.snapshot,revision=excluded.revision", [identity,root,path,try Self.json(note),exists ? Self.hash(bytes) : "absent"])
        return changed
    }

    public func observeMoveDestination(root: String, path: String, note: [String:Any]) throws {
        guard let saved = try snapshot(root:root,path:path),
              note["root"] as? String == root, note["path"] as? String == path, Self.flag(note["exists"]) == false,
              let previous = saved["file"] as? [String:Any], let observed = note["file"] as? [String:Any],
              let file = Self.field(previous["file_id"]), observed["file_id"] as? String == file,
              let collection = Self.field(previous["collection_id"]), observed["collection_id"] as? String == collection,
              observed["relative_path"] as? String == path, (observed["path_version"] as? UInt64 ?? 0) == (previous["path_version"] as? UInt64 ?? 0),
              let generation = Self.field(saved["generation"]), note["generation"] as? String == generation,
              Self.flag(observed["deleted"]) != true, observed["entry_kind"] == nil else {
            throw WorkspaceFailure.invalid("Main could not verify the saved destination's absence. The working copy is preserved.")
        }
        _ = try refresh(note)
    }

    public func rejectedFileRenames(root: String, path: String, target: String) throws -> Set<String> {
        let rows = try rows("""
            SELECT * FROM remote_ops WHERE identity=? AND root=? AND path=? AND target=?
            AND kind='rename' AND directory='0' AND state='conflict'
            """, [identity,root,path,target])
        return Set(rows.compactMap { row in
            guard let id = row["id"], let request = try? Self.object(row["request"] ?? ""),
                  let receipt = try? Self.object(row["receipt"] ?? ""),
                  let checked = try? checkedNoteRequest(id, row:row, request:request, boxID:request["box_id"] as? String),
                  receipt["state"] as? String == "conflict", receipt["operation_id"] as? String == checked.operation,
                  receipt["root"] as? String == root, receipt["box_id"] as? String == checked.requestedBox else { return nil }
            return id
        })
    }

    public func enqueueFileRename(id: String, root: String, path: String, target: String, expected: String, retrying: Set<String>) throws {
        try sql("BEGIN IMMEDIATE")
        do {
            guard try retrying == rejectedFileRenames(root:root,path:path,target:target) else {
                throw WorkspaceFailure.invalid("The saved rename changed during review. Reopen the current path.")
            }
            _ = try enqueue(id:id,root:root,path:path,kind:"rename",target:target,expected:expected)
            for old in retrying {
                // This new request releases a terminal queue blocker. Its
                // original request, receipt and error stay available by ID.
                try sql("UPDATE remote_ops SET state='resolved' WHERE id=? AND identity=? AND state='conflict'", [old,identity])
            }
            try sql("COMMIT")
        } catch { try? sql("ROLLBACK"); throw error }
    }
    private func materialize(_ row: [String: String]) throws {
        guard ["edit","create"].contains(row["kind"] ?? "") else { return }
        let location = try fileURL(root:row["root"]!,path:row["path"]!)
        let current = files.fileExists(atPath:location.path) ? Self.hash(try Data(contentsOf:location)) : "absent"
        let bytes = Data(row["text"]!.utf8), after = Self.hash(bytes)
        if current == after { return }
        guard current == row["expected"] else { throw WorkspaceFailure.invalid("The local note changed before placement. No bytes were replaced.") }
        try write(bytes,location)
    }
    public func enqueue(id: String, root: String, path: String, kind: String, text: String = "", target: String = "", directory: Bool = false, expected: String = "") throws -> [String: String] {
        if kind == "edit" && (text.utf8.count > 512 * 1024 || text.contains("\0")) {
            throw WorkspaceFailure.refusedEdit("This edit needs valid text of up to 512 KiB. Correct the draft to save it.")
        }
        guard UUID(uuidString:id) != nil, Self.validPath(path), target.isEmpty || Self.validPath(target), Data(text.utf8).count <= 512 * 1024, !text.contains("\0") else { throw WorkspaceFailure.invalid("Invalid mobile file operation.") }
        if let old = try rows("SELECT * FROM remote_ops WHERE id=?", [id]).first {
            guard old["identity"] == identity,old["root"] == root,old["path"] == path,old["kind"] == kind,old["text"]?.utf8.elementsEqual(text.utf8) == true,old["target"] == target,old["expected"] == expected,
                  old["directory"] == (directory ? "1" : "0") else { throw WorkspaceFailure.invalid("That saved-operation ID belongs to different work.") }
            if ["prepared","held"].contains(old["state"] ?? ""),["edit","create"].contains(kind),old["request"] == "" {
                try materialize(old); try queueMaterialized(old)
                return try operation(id)!
            }
            return old
        }
        guard try !notePlacementBlocks(root: root, path: path), try target.isEmpty || !notePlacementBlocks(root: root, path: target) else {
            throw WorkspaceFailure.invalid("Main accepted an operation here. Review its unfinished local placement before changing this path.")
        }
        if kind == "edit" {
            guard try read(root:root,path:path)["revision"] as? String == expected else { throw WorkspaceFailure.invalid("The local note changed. Preserve the open draft and reload its current revision.") }
            guard try snapshot(root:root,path:path) != nil || pending(root:root,path:path).contains(where: { $0["kind"] == "create" }) else { throw WorkspaceFailure.invalid("This note has no saved Main binding.") }
        }
        let staged = ["edit","create"].contains(kind)
        if staged { try write(Data(text.utf8),base.appendingPathComponent("payloads/remote-" + id)) }
        try sql("INSERT INTO remote_ops (id,identity,root,path,kind,target,text,directory,expected,state,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", [id,identity,root,path,kind,target,text,directory ? "1" : "0",expected,staged ? "prepared" : "queued",ISO8601DateFormatter().string(from:Date())])
        let row = try rows("SELECT * FROM remote_ops WHERE id=?", [id]).first!
        if staged { do { try materialize(row); try queueMaterialized(row) } catch { try state(id,"held",error:"Local placement needs review; the saved payload is retained."); throw error } }
        return try rows("SELECT * FROM remote_ops WHERE id=?", [id]).first!
    }

    private static let editRefusal = "{\"refusal\":\"pre_journal\"}"

    private func queueMaterialized(_ row: [String:String]) throws {
        try sql("BEGIN IMMEDIATE")
        do {
            try state(row["id"]!,"queued")
            if row["kind"] == "edit" { try resolveRefusedEdits(before:row) }
            try sql("COMMIT")
        } catch { try? sql("ROLLBACK"); throw error }
    }

    private func resolveRefusedEdits(before row: [String:String]) throws {
        // The replacement is already materialized. Keep the refused request and
        // its payload in the journal and release only the delivery block.
        try sql("""
            UPDATE remote_ops SET state='resolved' WHERE identity=? AND root=? AND path=?
            AND rowid < (SELECT rowid FROM remote_ops WHERE id=? AND identity=?)
            AND kind='edit' AND state='held' AND receipt=? AND text<>?
            """, [identity,row["root"]!,row["path"]!,row["id"]!,identity,Self.editRefusal,row["text"]!])
    }

    @discardableResult
    public func holdRefusedEdit(_ id: String, error: String) throws -> Bool {
        guard let row = try operation(id), row["kind"] == "edit", ["sending","queued"].contains(row["state"] ?? ""),
              row["receipt"] == "" else { return false }
        try sql("BEGIN IMMEDIATE")
        do {
            try recordReceipt(id,state:"held",receipt:["refusal":"pre_journal"],error:error)
            if let successor = try rows("""
                SELECT * FROM remote_ops WHERE identity=? AND root=? AND path=?
                AND rowid > (SELECT rowid FROM remote_ops WHERE id=? AND identity=?)
                AND kind='edit' AND state='queued' AND text<>? ORDER BY rowid LIMIT 1
                """, [identity,row["root"]!,row["path"]!,id,identity,row["text"]!]).first {
                try resolveRefusedEdits(before:successor)
            }
            try sql("COMMIT")
        } catch { try? sql("ROLLBACK"); throw error }
        return true
    }

    public func refusedEditHistory() throws -> [[String:String]] {
        try rows("""
            SELECT id,root,path,error FROM remote_ops WHERE identity=? AND state='resolved' AND receipt=?
            ORDER BY rowid DESC LIMIT 50
            """, [identity,Self.editRefusal])
    }

    public func refusedEditText(_ id: String) throws -> String {
        guard let row = try operation(id), row["receipt"] == Self.editRefusal, let text = row["text"] else {
            throw WorkspaceFailure.invalid("The refused edit is unavailable on this connection.")
        }
        return text
    }

    public func retainedCopy(_ id: String, root: String) throws -> URL {
        guard let row = try operation(id), row["root"] == root,
              let path = row["path"], let target = row["target"] else {
            throw WorkspaceFailure.invalid("This saved change is unavailable on the current connection.")
        }
        if row["kind"] == "upload", let raw = row["text"],
           let staged = try Self.object(raw)["staging"] as? String {
            let source = URL(fileURLWithPath:staged).standardizedFileURL
            let staging = base.resolvingSymlinksInPath().appendingPathComponent("uploads")
            if source.resolvingSymlinksInPath().path.hasPrefix(staging.path + "/"),
               try source.resourceValues(forKeys:[.isRegularFileKey]).isRegularFile == true { return source }
        }
        if row["state"] == "placement_held", row["kind"] == "rename" {
            if row["directory"] == "1",
               let witness = try rows("SELECT source_identity FROM remote_tree_placement WHERE id=?", [id]).first?["source_identity"] {
                for candidate in [path,target] {
                    if let location = try? treeLocation(root:root,path:candidate), location.identity == witness { return location.url }
                }
            } else if let raw = row["receipt"], let receipt = try? Self.object(raw),
                      let accepted = try? checkedNoteAcceptance(id,row:row,receipt:receipt,boxID:nil),
                      let text = accepted.result["text"] as? String {
                let directory = files.temporaryDirectory.appendingPathComponent("LoomExports/" + UUID().uuidString)
                try files.createDirectory(at:directory,withIntermediateDirectories:true)
                let copy = directory.appendingPathComponent((target as NSString).lastPathComponent)
                try write(Data(text.utf8),copy)
                return copy
            } else if let raw = try rows("SELECT witness FROM remote_note_placement WHERE id=?", [id]).first?["witness"],
                      let witness = try? JSONDecoder().decode(NotePlacementWitness.self,from:Data(raw.utf8)),
                      let original = witness.original {
                for candidate in [path,target] {
                    if let location = try? fileURL(root:root,path:candidate),
                       let replica = try? noteReplica(location,directory:false), replica == original { return location }
                }
            }
        }
        throw WorkspaceFailure.invalid("A retained copy could not be verified. Any saved bytes remain on this device.")
    }
    public func next(excluding: Set<String> = [], category: String = "all") throws -> [String: String]? {
        let placements = try localTreePlacements() + localNotePlacements()
        var after = "0"
        while true {
            let batch = try rows("""
                SELECT o.rowid AS queue_order,o.* FROM remote_ops o
                WHERE o.identity=? AND o.rowid>CAST(? AS INTEGER)
                  AND (?='all' OR (?='uploads' AND o.kind='upload') OR (?='notes' AND o.kind<>'upload'))
                  AND o.state IN ('queued','sending','pending')
                  AND NOT EXISTS (SELECT 1 FROM remote_ops p WHERE p.identity=o.identity AND p.root=o.root
                    AND p.path=o.path AND p.rowid<o.rowid AND p.state NOT IN ('accepted','resolved'))
                ORDER BY o.rowid LIMIT 64
                """, [identity, after, category, category, category])
            if var next = try batch.first(where: { row in
                guard let id = row["id"], !excluding.contains(id) else { return false }
                let paths = [row["path"], row["target"]].compactMap { $0 }
                guard !placements.contains(where: { $0["root"] == row["root"] && Self.treeMove($0, overlaps: paths) }) else { return false }
                let directoryChange = Self.changesDirectory(row)
                // A failed or deferred parent still owns its namespace until
                // Main accepts it and any local placement finishes.
                let earlier = try rows("""
                    SELECT path,target FROM remote_ops WHERE identity=? AND root=? AND rowid<CAST(? AS INTEGER)
                      AND state NOT IN ('accepted','resolved')
                      AND (?='1' OR (directory='1' AND kind IN ('mkdir','rename','delete')))
                    """, [identity, row["root"]!, row["queue_order"]!, directoryChange ? "1" : "0"])
                return !earlier.contains { Self.treeMove($0, overlaps: paths) }
            }) {
                next.removeValue(forKey: "queue_order")
                return next
            }
            guard batch.count == 64, let cursor = batch.last?["queue_order"] else { return nil }
            after = cursor
        }
    }

    private static func changesDirectory(_ row: [String:String]) -> Bool {
        row["directory"] == "1" && ["mkdir","rename","delete"].contains(row["kind"] ?? "")
    }
    public func operation(_ id: String) throws -> [String:String]? { try rows("SELECT * FROM remote_ops WHERE id=? AND identity=?", [id,identity]).first }
    public static func isSourceAccepted(_ state: String?) -> Bool {
        state == "accepted" || state == "placement_pending" || state == "placement_held"
    }

    public func saveRequest(_ id: String, _ request: [String:Any]) throws {
        let raw = try Self.json(request)
        guard let row = try operation(id), row["request"] == "" || row["request"] == raw else { throw WorkspaceFailure.invalid("A transmitted operation cannot change its request.") }
        guard !Self.isSourceAccepted(row["state"]), row["state"] != "resolved" else {
            throw WorkspaceFailure.invalid("This saved operation must not be sent again.")
        }
        try sql("UPDATE remote_ops SET request=?,state='sending',error='' WHERE id=? AND identity=? AND state NOT IN ('accepted','placement_pending','placement_held','resolved')", [raw,id,identity])
    }

    public func state(_ id: String, _ state: String, error: String = "") throws {
        try sql("""
            UPDATE remote_ops SET state=?,error=? WHERE id=? AND identity=?
            AND (state NOT IN ('accepted','placement_pending','placement_held','resolved')
                 OR (state='placement_pending' AND ? IN ('accepted','placement_held')))
            """, [state,error,id,identity,state])
    }

    private struct NoteRequest {
        let root: String
        let path: String
        let destination: String
        let kind: String
        let directory: Bool
        let metadata: Bool
        let operation: String
        let file: String
        let base: String
        let generation: String
        let requestedBox: String?
    }

    private struct NoteAcceptance {
        let request: NoteRequest
        let result: [String:Any]
        let file: [String:Any]
    }

    private static func field(_ value: Any?) -> String? {
        guard let string = value as? String, !string.isEmpty, !string.contains("\0") else { return nil }
        return string
    }

    private static func flag(_ value: Any?) -> Bool? {
        guard let number = value as? NSNumber, CFGetTypeID(number) == CFBooleanGetTypeID() else { return nil }
        return number.boolValue
    }

    private static func validBox(_ value: String) -> Bool {
        value.range(of: #"^box_[A-Za-z0-9][A-Za-z0-9_-]{1,100}$"#, options: .regularExpression) != nil
    }

    private static func isFilingRoot(_ root: String) -> Bool {
        root == "box" || root == "storage" || (root.hasPrefix("box:") && validBox(String(root.dropFirst(4))))
    }

    // Only named Boxes encode an owner in their ref. Storage carries the
    // configured owner in the saved request, including during crash recovery.
    private static func owner(_ root: String, current: String?, requested: String?) -> String? {
        root.hasPrefix("box:") ? String(root.dropFirst(4)) : current ?? requested
    }

    private func checkedNoteRequest(_ id: String, row: [String:String], request: [String:Any], boxID: String?) throws -> NoteRequest {
        let mismatch = WorkspaceFailure.invalid("The saved note request does not match this device and operation. Review the saved edit before sending it.")
        let client = identity.split(separator: "/", omittingEmptySubsequences: false).last ?? ""
        let metadata = request["_route"] as? String == "actions"
        let prefix = metadata ? "desktop_action_mobile_" : "desktop_mobile_"
        let operation = prefix + Self.hash(Data(client.utf8)).prefix(24) + "_" + id
        guard !client.isEmpty, UUID(uuidString: id) != nil, row["id"] == id, row["identity"] == identity,
              let root = row["root"], Self.isFilingRoot(root),
              let path = row["path"], Self.validPath(path), let target = row["target"],
              let kind = row["kind"], ["edit","create","mkdir","rename","delete"].contains(kind),
              let directoryFlag = row["directory"], ["0","1"].contains(directoryFlag),
              let text = row["text"], text.utf8.count <= 512 * 1024, !text.contains("\0"),
              ["edit","create"].contains(kind) || text.isEmpty,
              let requestPath = request["path"] as? String, path.utf8.elementsEqual(requestPath.utf8),
              request["root"] as? String == root, request["operation_id"] as? String == operation,
              let source = Self.field(request["file_id"]), let base = Self.field(request["base_id"]),
              let generation = Self.field(request["generation"]),
              request["kind"] as? String == (["create","mkdir"].contains(kind) ? "edit" : kind)
        else { throw mismatch }
        let directory = directoryFlag == "1"
        guard (!directory || ["mkdir","delete"].contains(kind)), kind != "mkdir" || directory else { throw mismatch }
        if kind == "rename" {
            guard Self.validPath(target), !Self.treePathsOverlap(path, target),
                  let value = request["target"] as? String, target.utf8.elementsEqual(value.utf8) else { throw mismatch }
        } else {
            guard target.isEmpty, request["target"] == nil || request["target"] as? String == "" else { throw mismatch }
        }
        if metadata {
            guard !directory, ["rename","delete"].contains(kind), text.isEmpty,
                  request["text"] == nil, request["directory"] == nil else { throw mismatch }
        } else {
            guard request["_route"] == nil, let sent = request["text"] as? String, sent.utf8.elementsEqual(text.utf8),
                  (request["directory"] == nil ? !directory : Self.flag(request["directory"]) == directory) else { throw mismatch }
        }
        let requestedBox = Self.field(request["box_id"])
        let scopedBox = Self.owner(root, current: boxID, requested: requestedBox)
        guard root != "storage" || requestedBox != nil,
              boxID == nil || (boxID.map(Self.validBox) == true && boxID == scopedBox),
              request["box_id"] == nil || requestedBox.map(Self.validBox) == true,
              requestedBox == nil || scopedBox == nil || requestedBox == scopedBox else { throw mismatch }
        return NoteRequest(root: root, path: path, destination: kind == "rename" ? target : path, kind: kind,
                           directory: directory, metadata: metadata, operation: operation, file: source,
                           base: base, generation: generation, requestedBox: requestedBox)
    }

    public func validateNoteRequest(_ id: String, request: [String:Any], boxID: String? = nil) throws {
        guard let row = try operation(id), ["queued","sending","pending"].contains(row["state"] ?? ""),
              try row["request"] == "" || row["request"] == Self.json(request) else {
            throw WorkspaceFailure.invalid("This saved operation is no longer available to send.")
        }
        _ = try checkedNoteRequest(id, row: row, request: request, boxID: boxID)
    }

    private func checkedNoteAcceptance(_ id: String, row: [String:String], receipt: [String:Any], boxID: String?) throws -> NoteAcceptance {
        let mismatch = WorkspaceFailure.invalid("Main did not return an exact accepted receipt for this saved note operation.")
        guard let raw = row["request"], let saved = try? Self.object(raw) else { throw mismatch }
        let request = try checkedNoteRequest(id, row: row, request: saved, boxID: boxID)
        let receivedBox = Self.field(receipt["box_id"])
        let scopedBox = Self.owner(request.root, current: boxID, requested: request.requestedBox)
        // Pre-Box Personal operations have no Box field in their retained reply.
        guard receipt["state"] as? String == "accepted", receipt["root"] as? String == request.root,
              receipt["operation_id"] as? String == request.operation,
              receipt["box_id"] == nil || receivedBox.map(Self.validBox) == true,
              request.requestedBox == nil || request.requestedBox == receivedBox,
              request.root == "box" || receivedBox == scopedBox,
              receivedBox == nil || scopedBox == nil || receivedBox == scopedBox,
              let result = request.metadata ? receipt : receipt["note"] as? [String:Any],
              result["root"] as? String == request.root, let path = result["path"] as? String,
              path.utf8.elementsEqual(request.destination.utf8),
              result["generation"] as? String == request.generation, Self.field(result["base_id"]) != nil,
              let file = result["file"] as? [String:Any], file["file_id"] as? String == request.file,
              Self.field(file["collection_id"]) != nil,
              let relative = file["relative_path"] as? String,
              (request.metadata ? relative.utf8.elementsEqual(path.utf8) : Self.treeReceiptPrefix(path, relative: relative) != nil)
        else { throw mismatch }
        let deleted = request.kind == "delete"
        guard (file["deleted"] == nil ? !deleted : Self.flag(file["deleted"]) == deleted),
              request.directory ? file["entry_kind"] as? String == "directory" :
                file["entry_kind"] == nil || ["", "file"].contains(file["entry_kind"] as? String ?? "?") else { throw mismatch }
        if !request.metadata {
            guard Self.flag(result["exists"]) == !deleted, let text = result["text"] as? String,
                  !text.contains("\0"), (!deleted && !request.directory || text.isEmpty),
                  result["hash"] as? String == "sha256:" + Self.hash(Data(text.utf8)) else { throw mismatch }
        }
        return NoteAcceptance(request: request, result: result, file: file)
    }

    public func accept(_ id: String, receipt: [String:Any], boxID: String? = nil) throws {
        try acceptNoteReply(id, receipt: receipt, boxID: boxID, metadata: false)
    }

    public func acceptMetadata(_ id: String, receipt: [String:Any], boxID: String? = nil) throws {
        try acceptNoteReply(id, receipt: receipt, boxID: boxID, metadata: true)
    }

    private func acceptNoteReply(_ id: String, receipt: [String:Any], boxID: String?, metadata: Bool) throws {
        guard let row = try operation(id) else { throw WorkspaceFailure.invalid("The saved note operation is missing.") }
        let rawReceipt = try Self.json(receipt)
        if Self.isSourceAccepted(row["state"]) {
            guard row["receipt"] == rawReceipt else { throw WorkspaceFailure.invalid("The saved note receipt cannot be replaced.") }
            return
        }
        let checked = try checkedNoteAcceptance(id, row: row, receipt: receipt, boxID: boxID)
        guard checked.request.metadata == metadata, let request = row["request"],
              ["queued","sending","pending"].contains(row["state"] ?? "") else {
            throw WorkspaceFailure.invalid("This saved operation needs review before accepting a receipt.")
        }
        try sql("""
            UPDATE remote_ops SET state='placement_pending',receipt=?,error=''
            WHERE id=? AND identity=? AND request=? AND state IN ('queued','sending','pending')
            """, [rawReceipt,id,identity,request])
        guard try operation(id)?["receipt"] == rawReceipt else {
            throw WorkspaceFailure.invalid("This saved operation changed before the receipt could be retained.")
        }
        if let failure = try finishNotePlacement(id) { throw failure }
    }

    private struct NotePlacementReview: LocalizedError {
        let errorDescription: String?
        init(_ message: String) { errorDescription = message }
    }

    private struct NoteReplica: Codable, Equatable {
        let inode: String
        let revision: String
    }

    private struct NotePlacementWitness: Codable {
        let version: Int
        let original: NoteReplica?
        let staged: NoteReplica?
        let binding: String?
        let successor: String?
    }

    private func localNotePlacements() throws -> [[String:String]] {
        try rows("""
            SELECT id,root,path,target,state FROM remote_ops
            WHERE identity=? AND state IN ('placement_pending','placement_held')
                  AND kind<>'upload' AND NOT (kind='rename' AND directory='1')
            ORDER BY rowid
            """, [identity])
    }

    private func notePlacementBlocks(root: String, path: String) throws -> Bool {
        try localNotePlacements().contains { $0["root"] == root && Self.treeMove($0, overlaps: [path]) }
    }

    public func recoverNotePlacements() throws {
        for row in try localNotePlacements() where row["state"] == "placement_pending" {
            if let id = row["id"] { _ = try finishNotePlacement(id) }
        }
    }

    private func finishNotePlacement(_ id: String) throws -> NotePlacementReview? {
        guard let row = try operation(id), row["state"] == "placement_pending" else { return nil }
        do {
            guard let raw = row["receipt"], let receipt = try? Self.object(raw),
                  let accepted = try? checkedNoteAcceptance(id, row: row, receipt: receipt, boxID: nil) else {
                throw NotePlacementReview("Verify the saved request and accepted receipt before placing local copies.")
            }
            try placeNote(id, row: row, accepted: accepted)
            return nil
        } catch let review as NotePlacementReview {
            try state(id, "placement_held", error: "Main accepted the operation. \(review.localizedDescription) The journal and local copies are retained.")
            return review
        }
    }

    private func noteReplica(_ location: URL, directory: Bool, allowPopulated: Bool = false) throws -> NoteReplica? {
        let failure = NotePlacementReview("A replica path is ambiguous or has an unexpected local item. Review the local name and its parent folders.")
        let components = location.pathComponents.dropFirst(base.pathComponents.count)
        var parent = base
        for index in components.indices {
            let component = components[index]
            let expected = Self.treePathKey(component)
            guard let names = try? files.contentsOfDirectory(atPath: parent.path) else { throw failure }
            let matching = names.filter { Self.treePathKey($0) == expected }
            guard !matching.isEmpty else { return nil }
            guard matching.count == 1, matching[0] == component else { throw failure }
            parent.appendPathComponent(component)
            var info = stat()
            guard lstat(parent.path, &info) == 0 else { throw failure }
            let type = info.st_mode & S_IFMT
            if index != components.index(before: components.endIndex) {
                guard type == S_IFDIR else { throw failure }
                continue
            }
            let revision: String
            if directory {
                guard type == S_IFDIR else { throw failure }
                if !allowPopulated {
                    guard let children = try? files.contentsOfDirectory(atPath: parent.path) else { throw failure }
                    guard children.isEmpty else { throw NotePlacementReview("Review the local directory contents before placing an empty-directory operation.") }
                }
                revision = "directory"
            } else {
                guard type == S_IFREG, info.st_size <= 512 * 1024, let data = try? Data(contentsOf: parent) else { throw failure }
                revision = Self.hash(data)
            }
            let inode = "\(info.st_dev):\(info.st_ino):\(info.st_birthtimespec.tv_sec):\(info.st_birthtimespec.tv_nsec)"
            return NoteReplica(inode: inode, revision: revision)
        }
        throw failure
    }

    private func moveNoteReplica(_ source: URL, to destination: URL, replica: NoteReplica, directory: Bool) throws {
        let review = NotePlacementReview("The source or destination no longer matches the recorded local item. Compare both locations before retrying placement.")
        let from = try noteReplica(source, directory: directory), to = try noteReplica(destination, directory: directory)
        if from == replica, to == nil {
            try prepareParent(destination)
            guard try noteReplica(source, directory: directory) == replica, try noteReplica(destination, directory: directory) == nil,
                  renamex_np(source.path, destination.path, UInt32(RENAME_EXCL)) == 0 else { throw review }
        }
        guard try noteReplica(source, directory: directory) == nil, try noteReplica(destination, directory: directory) == replica else { throw review }
        for parent in Set([source.deletingLastPathComponent().path, destination.deletingLastPathComponent().path]) {
            let descriptor = open(parent, O_RDONLY | O_DIRECTORY | O_NOFOLLOW)
            guard descriptor >= 0 else { throw review }
            defer { close(descriptor) }
            guard fsync(descriptor) == 0 else { throw WorkspaceFailure.invalid("Local note placement needs a filesystem retry.") }
        }
    }

    private func noteSuccessor(_ id: String, source: NoteRequest, revision: String) throws -> (first: String, revision: String)? {
        let pending = try rows("""
            SELECT id,path,target,kind,state,expected,text,request,rowid AS queue_order FROM remote_ops
            WHERE identity=? AND root=? AND id<>? AND state NOT IN ('accepted','resolved') ORDER BY rowid
            """, [identity, source.root, id]).filter { row in
                var paths = [row["path"], row["target"]].compactMap { $0 }.filter { !$0.isEmpty }
                if source.kind == "mkdir" {
                    let prefix = Self.treePathKey(source.path) + "/"
                    paths.removeAll { Self.treePathKey($0).hasPrefix(prefix) }
                }
                return paths.contains { Self.treePathsOverlap($0, source.path) || Self.treePathsOverlap($0, source.destination) }
            }
        guard let first = pending.first else { return nil }
        let conflict = NotePlacementReview("Review the pending local work at the source or destination before placing the accepted operation.")
        guard ["edit","create"].contains(source.kind), let firstID = first["id"],
              let order = try rows("SELECT rowid AS queue_order FROM remote_ops WHERE id=? AND identity=?", [id, identity]).first?["queue_order"],
              let current = Int64(order) else { throw conflict }
        var latest = revision
        for row in pending {
            guard row["path"]?.utf8.elementsEqual(source.path.utf8) == true, row["kind"] == "edit",
                  row["request"] == "", row["state"] == "queued", row["expected"] == latest,
                  let order = row["queue_order"].flatMap(Int64.init), order > current, let text = row["text"] else { throw conflict }
            latest = Self.hash(Data(text.utf8))
        }
        return (firstID, latest)
    }

    private func noteResultBinding(_ accepted: NoteAcceptance, cached: [String:String]?) throws -> [String:Any]? {
        let source = accepted.request
        var downloaded: [String:Any]?
        if let cached {
            guard let raw = cached["snapshot"], let binding = try? Self.object(raw),
                  binding["root"] as? String == source.root, binding["path"] as? String == source.path,
                  let file = binding["file"] as? [String:Any], file["file_id"] as? String == source.file,
                  (file["collection_id"] == nil || file["collection_id"] as? String == accepted.file["collection_id"] as? String),
                  let oldRelative = file["relative_path"] as? String,
                  let newRelative = accepted.file["relative_path"] as? String,
                  let newPrefix = Self.treeReceiptPrefix(source.destination, relative: newRelative)
            else { throw NotePlacementReview("The cached source binding changed. Compare the saved Main reply with the local binding.") }
            if binding["moved_binding_stale"] as? Bool != true || source.metadata {
                guard binding["generation"] as? String == source.generation,
                      source.metadata || binding["base_id"] as? String == source.base,
                      let oldPrefix = Self.treeReceiptPrefix(source.path, relative: oldRelative),
                      oldPrefix.utf8.elementsEqual(newPrefix.utf8)
                else { throw NotePlacementReview("The saved Main reply no longer matches the local base or collection path. Review the source binding.") }
            }
            downloaded = binding
        }
        if source.kind == "delete" { return nil }
        if !source.metadata { return accepted.result }
        guard var result = downloaded else { return nil }
        for key in ["file", "path", "base_id", "generation"] { result[key] = accepted.result[key] }
        result["moved_binding_stale"] = true
        return result
    }

    private func placeNote(_ id: String, row: [String:String], accepted: NoteAcceptance) throws {
        let source = accepted.request, root = source.root, path = source.path, destination = source.destination
        guard let text = row["text"] else { throw NotePlacementReview("Review the missing saved local payload.") }
        let editRevision = Self.hash(Data(text.utf8))
        let successor = try noteSuccessor(id, source: source, revision: editRevision)
        let prior = try treeSnapshots(root: root, path: path)
        let targetBindings = source.kind == "rename" ? try treeSnapshots(root: root, path: destination) : []
        guard !prior.contains(where: { $0["path"] != path }),
              targetBindings.allSatisfy({ !source.directory && $0["path"] == destination && $0["revision"] == "absent" })
        else { throw NotePlacementReview("Review the existing local bindings at the source or destination.") }
        let cached = prior.first
        let result = try noteResultBinding(accepted, cached: cached)
        let resultBytes = Data((result?["text"] as? String ?? "").utf8)
        let resultRevision = source.directory ? "directory" : Self.hash(resultBytes)
        guard let originalURL = try? fileURL(root: root, path: path),
              let destinationURL = try? fileURL(root: root, path: destination) else {
            throw NotePlacementReview("A replica path is unsafe or contains a symbolic link. Review the local path.")
        }
        let recovery = base.appendingPathComponent("recovery/main/note-" + id)
        let stage = recovery.appendingPathComponent("staged"), retained = recovery.appendingPathComponent("previous")
        let bindingHash = try cached.map { Self.hash(Data(try Self.json($0).utf8)) }
        let writing = ["edit","create"].contains(source.kind), rename = source.kind == "rename"
        // A saved child create can already have made the replica directory.
        // Bind the accepted parent in place without moving any local children.
        let scaffold = try source.kind == "mkdir" && hasMaterializedChildCreation(root:root,path:path)
        let original: NoteReplica?
        let saved: NotePlacementWitness?
        if let raw = try rows("SELECT witness FROM remote_note_placement WHERE id=?", [id]).first?["witness"] {
            guard let record = try? JSONDecoder().decode(NotePlacementWitness.self, from: Data(raw.utf8)), record.version == 1,
                  record.binding == bindingHash, record.successor == successor?.first else {
                throw NotePlacementReview("The placement record no longer matches the local binding or pending edits. Compare the retained copies.")
            }
            saved = record; original = record.original
        } else {
            saved = nil; original = try noteReplica(originalURL, directory: source.directory, allowPopulated:scaffold)
        }
        let revision = original?.revision
        if (writing && revision != (successor?.revision ?? editRevision)) ||
            (!writing && revision != nil && revision != cached?["revision"] && !scaffold) ||
            (!writing && !source.directory && revision == nil && cached?["revision"] != nil && cached?["revision"] != "absent") ||
            (rename && !source.metadata && revision != nil && revision != resultRevision) ||
            (source.metadata && result != nil && revision != resultRevision) ||
            (source.kind == "mkdir" && original != nil && !scaffold) {
            throw NotePlacementReview("The working copy changed or is missing. Compare its bytes with the saved Main reply before placing it.")
        }
        let stagesResult = (source.kind == "mkdir" && original == nil) || (writing && successor == nil && revision != resultRevision) ||
            (rename && !source.metadata && original == nil)
        let witness: NotePlacementWitness
        if let saved {
            guard stagesResult ? saved.staged?.revision == resultRevision : saved.staged == nil else {
                throw NotePlacementReview("The saved placement record is missing the expected staged result. Compare the retained copies.")
            }
            witness = saved
        } else {
            if rename, try noteReplica(destinationURL, directory: source.directory) != nil {
                throw NotePlacementReview("The local move destination is occupied. Review both copies before moving either one.")
            }
            var staged: NoteReplica?
            if stagesResult {
                guard resultBytes.count <= 512 * 1024 else { throw NotePlacementReview("Review the Main reply, which exceeds the editable size on this device.") }
                if try noteReplica(stage, directory: source.directory) == nil {
                    if source.directory { try files.createDirectory(at: stage, withIntermediateDirectories: true) }
                    else { try write(resultBytes, stage) }
                }
                staged = try noteReplica(stage, directory: source.directory)
                guard staged?.revision == resultRevision else { throw NotePlacementReview("The staged local result needs review.") }
            }
            witness = NotePlacementWitness(version: 1, original: original, staged: staged, binding: bindingHash, successor: successor?.first)
            let raw = String(decoding: try JSONEncoder().encode(witness), as: UTF8.self)
            try sql("INSERT INTO remote_note_placement(id,witness) VALUES(?,?)", [id, raw])
        }

        // The witnessed data survives a rollback of the binding transaction.
        try sql("BEGIN IMMEDIATE")
        do {
            guard try operation(id)?["state"] == "placement_pending" else { try sql("ROLLBACK"); return }
            let currentSuccessor = try noteSuccessor(id, source: source, revision: editRevision)
            guard try treeSnapshots(root: root, path: path) == prior,
                  try source.kind != "rename" || treeSnapshots(root: root, path: destination) == targetBindings,
                  currentSuccessor?.first == successor?.first, currentSuccessor?.revision == successor?.revision else {
                throw NotePlacementReview("The local binding or dependent edit changed during placement. Review the retained copies.")
            }
            if let original = witness.original, source.kind == "rename" {
                try moveNoteReplica(originalURL, to: destinationURL, replica: original, directory: source.directory)
            } else {
                let retirement = source.kind == "delete" || (witness.staged != nil && witness.original != nil)
                if retirement, let original = witness.original {
                    // A completed replacement occupies the old path. Its inode is
                    // independent evidence that the earlier retirement succeeded.
                    if let staged = witness.staged, try noteReplica(destinationURL, directory: source.directory) == staged {
                        guard try noteReplica(retained, directory: source.directory) == original else {
                            throw NotePlacementReview("The retained working copy could not be verified after placement.")
                        }
                    } else { try moveNoteReplica(originalURL, to: retained, replica: original, directory: source.directory) }
                } else {
                    let current = try noteReplica(originalURL, directory: source.directory, allowPopulated:scaffold && witness.staged == nil)
                    guard current == witness.original || (path == destination && witness.staged != nil && current == witness.staged) else {
                        throw NotePlacementReview("The working copy changed during local placement. Review it before retrying.")
                    }
                }
                if let staged = witness.staged {
                    try moveNoteReplica(stage, to: destinationURL, replica: staged, directory: source.directory)
                } else if source.kind == "rename", try noteReplica(destinationURL, directory: source.directory) != nil {
                    throw NotePlacementReview("A local item now occupies the move destination. Review it before continuing.")
                }
            }
            if let successor, resultBytes != Data(text.utf8) {
                try state(successor.first, "held", error: "Main merged other content into the preceding edit. Review this saved successor against that accepted version.")
            }
            try sql("DELETE FROM remote_files WHERE identity=? AND root=? AND path=?", [identity, root, path])
            if !targetBindings.isEmpty {
                try sql("DELETE FROM remote_files WHERE identity=? AND root=? AND path=? AND revision='absent'", [identity, root, destination])
            }
            if let result {
                try sql("INSERT INTO remote_files VALUES(?,?,?,?,?)", [identity, root, destination, try Self.json(result), resultRevision])
            }
            try sql("DELETE FROM remote_entries WHERE identity=? AND root=? AND path IN (?,?)", [identity, root, path, destination])
            if source.kind != "edit" { try invalidatePages(root:root,paths:[path,destination]) }
            try sql("DELETE FROM remote_note_placement WHERE id=?", [id])
            try state(id, "accepted")
            try sql("COMMIT")
        } catch {
            try? sql("ROLLBACK")
            throw error
        }
    }

    private func hasMaterializedChildCreation(root: String,path: String) throws -> Bool {
        let prefix = path + "/"
        let children = try rows("""
            SELECT child.path,child.text FROM remote_ops child
            WHERE child.identity=? AND child.root=? AND child.path>=? AND child.path<?
              AND child.kind IN ('create','edit') AND child.state IN ('queued','sending','pending')
              AND EXISTS (SELECT 1 FROM remote_ops seed WHERE seed.identity=child.identity AND seed.root=child.root
                AND seed.path=child.path AND seed.kind='create' AND seed.rowid<=child.rowid
                AND seed.state IN ('queued','sending','pending'))
            """, [identity,root,prefix,path + "0"])
        return children.contains { child in
            let revision = try? read(root:root,path:child["path"]!)["revision"] as? String
            return revision == Self.hash(Data(child["text"]!.utf8))
        }
    }

    public func cachePage(root: String,path: String,cursor: String,value: [String:Any]) throws {
        try sql("INSERT INTO remote_pages VALUES(?,?,?,?,?) ON CONFLICT(identity,root,path,cursor) DO UPDATE SET value=excluded.value", [identity,root,path,cursor,try Self.json(value)])
    }
    public func page(root: String,path: String,cursor: String) throws -> [String:Any]? {
        guard let raw = try rows("SELECT value FROM remote_pages WHERE identity=? AND root=? AND path=? AND cursor=?", [identity,root,path,cursor]).first?["value"] else { return nil }
        return try Self.object(raw)
    }

    public func watchPosition(root: String, source: FileWatchSource) throws -> String? {
        try rows("SELECT cursor FROM remote_watch_positions WHERE identity=? AND root=? AND collection=? AND folder=?", [identity,root,source.collection,source.folder]).first?["cursor"]
    }

    // Keep the last offline page. The online reader retries marked pages, and
    // a restart cannot advance the cursor without retaining that invalidation.
    public func applyWatchPage(root: String, source: FileWatchSource, cursor: String, page: FileWatchPage, watched: [String], baseline: [String]) throws {
        let next = page.nextCursor
        let result = page.affectedFolders(watched: watched) + baseline
        if next == cursor && result.isEmpty { return }
        try sql("BEGIN IMMEDIATE")
        do {
            try markWatchPages(root: root, folders: result)
            if (cursor == "start" || page.status == "reset") && !baseline.isEmpty {
                if source.folder.isEmpty {
                    try sql("UPDATE remote_pages SET value=json_set(value,'$.stale',json('true')) WHERE identity=? AND root=? AND json_extract(value,'$.stale') IS NOT 1", [identity,root])
                } else {
                    try sql("""
                        UPDATE remote_pages SET value=json_set(value,'$.stale',json('true'))
                        WHERE identity=? AND root=? AND (path=? OR (path>=? AND path<?)) AND json_extract(value,'$.stale') IS NOT 1
                        """, [identity,root,source.folder,source.folder + "/",source.folder + "0"])
                }
            }
            for change in page.changes where change.kind == "directory" && !change.present {
                try sql("""
                    UPDATE remote_pages SET value=json_set(value,'$.stale',json('true'))
                    WHERE identity=? AND root=? AND path>=? AND path<?
                    """, [identity,root,change.path + "/",change.path + "0"])
            }
            if let next {
                try sql("""
                    INSERT INTO remote_watch_positions VALUES(?,?,?,?,?)
                    ON CONFLICT(identity,root,collection,folder) DO UPDATE SET cursor=excluded.cursor
                    """, [identity,root,source.collection,source.folder,next])
            } else if page.status == "reset" {
                try sql("DELETE FROM remote_watch_positions WHERE identity=? AND root=? AND collection=? AND folder=?", [identity,root,source.collection,source.folder])
            }
            try sql("COMMIT")
        } catch { try? sql("ROLLBACK"); throw error }
    }

    public func markWatchPages(root: String, folders: [String]) throws {
        for folder in Set(folders) {
            try sql("""
                UPDATE remote_pages SET value=json_set(value,'$.stale',json('true'))
                WHERE identity=? AND root=? AND path=? AND json_extract(value,'$.stale') IS NOT 1
                """, [identity,root,folder])
        }
    }
    public func cachedFiles(root: String) throws -> [[String:Any]] {
        try rows("SELECT path FROM remote_files WHERE identity=? AND root=? LIMIT 1000", [identity,root]).compactMap { try? read(root:root,path:$0["path"]!) }
    }
    public func searchCachedText(root: String, folder: String, query: String) throws -> [String:Any] {
        let needle = query.trimmingCharacters(in:.whitespacesAndNewlines)
        guard Self.validPath(folder,empty:true), !needle.isEmpty, needle.count <= 200 else {
            throw WorkspaceFailure.invalid("Choose a valid folder and search query.")
        }
        let paths = try rows("""
            SELECT path FROM remote_files WHERE identity=? AND root=? AND (?='' OR instr(path,?||'/')=1)
            ORDER BY path LIMIT 1001
            """, [identity,root,folder,folder])
        var hits: [[String:Any]] = [], scannedBytes = 0, limited = paths.count > 1000
        for row in paths.prefix(1000) {
            try Task.checkCancellation()
            guard let path = row["path"], let location = try? fileURL(root:root,path:path),
                  let (text,bytes) = try? readDownloadedText(location) else { continue }
            scannedBytes += bytes.count
            if scannedBytes > 8 * 1024 * 1024 { limited = true; break }
            if text.localizedCaseInsensitiveContains(needle) {
                if hits.count == 50 { limited = true; break }
                hits.append(["path":path,"name":(path as NSString).lastPathComponent])
            }
        }
        return ["items":hits,"complete":false,"origin":"downloaded",
                "notice":limited ? "Downloaded text search reached a limit. Narrow the query or folder." : "Coverage is limited to downloaded text."]
    }
    public func cacheEntry(root: String,path: String,value: [String:Any]) throws {
        try sql("INSERT INTO remote_entries VALUES(?,?,?,?) ON CONFLICT(identity,root,path) DO UPDATE SET value=excluded.value", [identity,root,path,try Self.json(value)])
    }
    public func cachedEntry(root: String,path: String) throws -> [String:Any]? {
        guard let raw = try rows("SELECT value FROM remote_entries WHERE identity=? AND root=? AND path=?", [identity,root,path]).first?["value"] else { return nil }
        return try Self.object(raw)
    }

    public func recordReceipt(_ id: String, state: String, receipt: [String:Any], error: String = "") throws {
        let raw = try Self.json(receipt)
        try sql("""
            UPDATE remote_ops SET state=?,receipt=?,error=? WHERE id=? AND identity=?
            AND (state NOT IN ('accepted','placement_pending','placement_held','resolved')
                 OR (kind='rename' AND directory='1' AND receipt=? AND
                     ((state='placement_pending' AND ? IN ('accepted','placement_held')) OR
                      (state='accepted' AND ?='placement_held'))))
            """, [state,raw,error,id,identity,raw,state,state])
    }
    public func invalidatePages(root: String, paths: [String]) throws {
        for path in Set(paths) {
            let parent = path.lastIndex(of: "/").map { String(path[..<$0]) } ?? ""
            try sql("""
                DELETE FROM remote_pages WHERE identity=? AND root=?
                  AND (path=? OR path=? OR (path>=? AND path<?))
                """, [identity,root,parent,path,path + "/",path + "0"])
        }
    }

    private struct TreeMove {
        let root: String
        let from: String
        let to: String
    }

    private struct TreePlacementReview: LocalizedError {
        let errorDescription: String?
        init(_ reason: String) { errorDescription = reason }
    }

    private static func treePathKey(_ path: String) -> String {
        path.precomposedStringWithCanonicalMapping.folding(options: .caseInsensitive, locale: Locale(identifier: "en_US_POSIX"))
    }

    private static func treePathsOverlap(_ first: String, _ second: String) -> Bool {
        guard !first.isEmpty, !second.isEmpty else { return false }
        let a = treePathKey(first), b = treePathKey(second)
        return a == b || a.hasPrefix(b + "/") || b.hasPrefix(a + "/")
    }

    private static func treeMove(_ row: [String:String], overlaps paths: [String]) -> Bool {
        [row["path"], row["target"]].compactMap { $0 }.contains { end in
            paths.contains { treePathsOverlap(end, $0) }
        }
    }

    // Historical summaries can be relative to a collection inside the Box.
    // Both paths must lose the same complete leading components.
    private static func treeReceiptPrefix(_ path: String, relative: String) -> String? {
        guard validPath(relative), relative.utf8.elementsEqual(relative.precomposedStringWithCanonicalMapping.utf8) else { return nil }
        if path.utf8.elementsEqual(relative.utf8) { return "" }
        let suffix = "/" + relative
        guard path.utf8.suffix(suffix.utf8.count).elementsEqual(suffix.utf8) else { return nil }
        return String(decoding: path.utf8.dropLast(suffix.utf8.count), as: UTF8.self)
    }

    private func checkedTreeRequest(_ id: String, row: [String:String], request: [String:Any], boxID: String?) throws -> TreeMove {
        let mismatch = WorkspaceFailure.invalid("The saved folder request does not match this device and operation.")
        // The journal identity ends with the client ID. Main namespaces mobile
        // operations with the first 12 bytes of that client's SHA-256 digest.
        let client = identity.components(separatedBy: "/").last ?? ""
        let operation = "desktop_tree_mobile_" + Self.hash(Data(client.utf8)).prefix(24) + "_" + id
        guard !client.isEmpty, row["identity"] == identity, UUID(uuidString: id) != nil,
              row["kind"] == "rename", row["directory"] == "1",
              let root = row["root"], Self.isFilingRoot(root),
              let from = row["path"], let to = row["target"], Self.validPath(from), Self.validPath(to),
              from.utf8.elementsEqual(from.precomposedStringWithCanonicalMapping.utf8),
              to.utf8.elementsEqual(to.precomposedStringWithCanonicalMapping.utf8),
              !Self.treePathsOverlap(from, to),
              request["root"] as? String == root,
              let requestFrom = request["from"] as? String, from.utf8.elementsEqual(requestFrom.utf8),
              let requestTo = request["to"] as? String, to.utf8.elementsEqual(requestTo.utf8),
              let confirmed = request["confirm"] as? NSNumber, CFGetTypeID(confirmed) == CFBooleanGetTypeID(), confirmed.boolValue,
              request["operation_id"] as? String == operation,
              let hash = request["plan_hash"] as? String, hash.utf8.count == 64,
              hash.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) })
        else { throw mismatch }
        let requestedBox = Self.field(request["box_id"])
        let scopedBox = Self.owner(root, current: boxID, requested: requestedBox)
        guard root != "storage" || requestedBox != nil,
              request["box_id"] == nil || requestedBox.map(Self.validBox) == true,
              scopedBox == nil || requestedBox == nil || requestedBox == scopedBox,
              boxID == nil || boxID == scopedBox else { throw mismatch }
        return TreeMove(root:root,from:from,to:to)
    }

    public func validateTreeRequest(_ id: String, request: [String:Any], boxID: String? = nil) throws {
        guard let row = try operation(id), ["queued","sending","pending"].contains(row["state"] ?? ""),
              try row["request"] == "" || row["request"] == Self.json(request) else {
            throw WorkspaceFailure.invalid("This saved folder move is no longer available to send.")
        }
        _ = try checkedTreeRequest(id,row:row,request:request,boxID:boxID)
    }

    private func checkedTreeMove(_ id: String, row: [String:String], receipt: [String:Any], boxID: String? = nil) throws -> TreeMove {
        let mismatch = WorkspaceFailure.invalid("Main did not return an exact accepted receipt for this saved folder move.")
        guard let raw = row["request"], let request = try? Self.object(raw) else { throw mismatch }
        let move = try checkedTreeRequest(id,row:row,request:request,boxID:boxID)
        let root = move.root, from = move.from, to = move.to
        guard receipt["state"] as? String == "accepted", receipt["root"] as? String == root,
              receipt["operation_id"] as? String == request["operation_id"] as? String,
              receipt["plan_hash"] as? String == request["plan_hash"] as? String,
              let receiptFrom = receipt["from"] as? String, let receiptTo = receipt["to"] as? String,
              let fromPrefix = Self.treeReceiptPrefix(from, relative: receiptFrom),
              let toPrefix = Self.treeReceiptPrefix(to, relative: receiptTo),
              fromPrefix.utf8.elementsEqual(toPrefix.utf8)
        else { throw mismatch }

        let requestedBox = request["box_id"] as? String
        let receivedBox = receipt["box_id"] as? String
        let expectedBox = Self.owner(root, current: boxID.flatMap { $0.isEmpty ? nil : $0 }, requested: requestedBox)
        guard receipt["box_id"] == nil || receivedBox.map(Self.validBox) == true,
              requestedBox == nil || (requestedBox == receivedBox && (expectedBox == nil || requestedBox == expectedBox)),
              root == "box" || receivedBox == expectedBox,
              receivedBox == nil || expectedBox == nil || receivedBox == expectedBox
        else { throw mismatch }
        return move
    }

    public func acceptTree(_ id: String, receipt: [String:Any], boxID: String? = nil) throws {
        guard let row = try operation(id) else { throw WorkspaceFailure.invalid("The saved folder operation is missing.") }
        _ = try checkedTreeMove(id, row: row, receipt: receipt, boxID: boxID)
        if ["accepted", "placement_pending", "placement_held"].contains(row["state"] ?? "") {
            guard row["receipt"] == (try Self.json(receipt)) else { throw WorkspaceFailure.invalid("The saved folder receipt cannot be replaced.") }
            if row["state"] != "placement_pending" { return }
        } else {
            guard ["queued", "sending", "pending"].contains(row["state"] ?? "") else {
                throw WorkspaceFailure.invalid("This saved folder operation needs review before accepting a receipt.")
            }
            try recordReceipt(id, state: "placement_pending", receipt: receipt)
        }
        if let failure = try finishTreePlacement(id) { throw failure }
    }

    private func localTreePlacements() throws -> [[String:String]] {
        try rows("""
            SELECT id,root,path,target,state FROM remote_ops
            WHERE identity=? AND kind='rename' AND directory='1' AND state IN ('placement_pending','placement_held')
            ORDER BY rowid
            """, [identity])
    }

    public func recoverTreePlacements() throws {
        for row in try localTreePlacements() where row["state"] == "placement_pending" {
            if let id = row["id"] { _ = try finishTreePlacement(id) }
        }
    }

    // The durable receipt is independent of the directory and cache transition.
    // If even recording a hold fails, leave the operation in local-only recovery.
    private func finishTreePlacement(_ id: String) throws -> Error? {
        guard let row = try operation(id), row["state"] == "placement_pending" else { return nil }
        let move: TreeMove
        do {
            guard let raw = row["receipt"] else { throw WorkspaceFailure.invalid("The saved folder receipt is missing.") }
            move = try checkedTreeMove(id, row: row, receipt: Self.object(raw))
        } catch {
            try state(id, "placement_held", error: "The saved folder acceptance could not be verified. Local copies are retained.")
            return error
        }
        do {
            try placeTree(id, move: move)
            return nil
        } catch let error as TreePlacementReview {
            try state(id, "placement_held", error: "Main accepted the folder move. \(error.localizedDescription) Local copies are retained.")
            return error
        }
    }

    private func treeSnapshots(root: String, path: String) throws -> [[String:String]] {
        // The range covers exactly the descendants in the BINARY path index.
        try rows("SELECT path,snapshot,revision FROM remote_files WHERE identity=? AND root=? AND path>=? AND path<? AND (path=? OR path>=?)",
                 [identity, root, path, path + "0", path, path + "/"])
    }

    private func treeDirectoryIdentity(_ url: URL) throws -> String? {
        var info = stat()
        guard lstat(url.path, &info) == 0 else {
            if errno == ENOENT { return nil }
            throw TreePlacementReview("A local folder path could not be verified.")
        }
        guard info.st_mode & S_IFMT == S_IFDIR else { throw TreePlacementReview("A local folder path is occupied by a different kind of item.") }
        return "\(info.st_dev):\(info.st_ino):\(info.st_birthtimespec.tv_sec):\(info.st_birthtimespec.tv_nsec)"
    }

    private func treeLocation(root: String, path: String) throws -> (url: URL, identity: String?) {
        guard let location = try? fileURL(root: root, path: path) else {
            throw TreePlacementReview("A local replica path is unsafe or contains a symbolic link.")
        }
        let parts = path.split(separator: "/")
        var parent = parts.reduce(location) { url, _ in url.deletingLastPathComponent() }
        var current = try treeDirectoryIdentity(parent)
        var ancestor = parent.deletingLastPathComponent()
        while ancestor.path != base.path {
            _ = try treeDirectoryIdentity(ancestor)
            ancestor.deleteLastPathComponent()
        }
        for part in parts {
            let name = String(part)
            guard current != nil else { return (location, nil) }
            let key = Self.treePathKey(name)
            guard let names = try? files.contentsOfDirectory(atPath: parent.path) else {
                throw TreePlacementReview("A local folder could not be inspected.")
            }
            let matches = names.filter { Self.treePathKey($0) == key }
            // Apple filesystems can return a decomposed spelling for the same
            // UTF-8 name. Distinct casing or several matching entries are aliases.
            guard matches.count <= 1, matches.first.map({ $0 == name }) ?? true else {
                throw TreePlacementReview("Local folder names alias each other on this device.")
            }
            parent.appendPathComponent(name)
            current = try treeDirectoryIdentity(parent)
            if current == nil, !matches.isEmpty { throw TreePlacementReview("The local folder name could not be resolved exactly.") }
        }
        return (location, current)
    }

    public func rememberTreeReplica(_ id: String, root: String, path: String) throws {
        guard let row = try operation(id), row["kind"] == "rename", row["directory"] == "1",
              row["root"] == root, row["path"] == path,
              let location = try? treeLocation(root:root,path:path), let saved = location.identity else { return }
        try sql("INSERT OR IGNORE INTO remote_tree_placement(id,source_identity) VALUES(?,?)", [id,saved])
    }

    private func placeTree(_ id: String, move: TreeMove) throws {
        let root = move.root, from = move.from, to = move.to
        let pending = try rows("SELECT id,path,target FROM remote_ops WHERE identity=? AND root=? AND state NOT IN ('accepted','resolved')",
                               [identity, root])
        guard !pending.contains(where: { $0["id"] != id && Self.treeMove($0, overlaps: [from, to]) }) else {
            throw TreePlacementReview("Pending work at the source or destination needs local placement review.")
        }
        let records = try treeSnapshots(root: root, path: from)
        guard try treeSnapshots(root: root, path: to).isEmpty else {
            throw TreePlacementReview("The destination already has a different cached binding.")
        }
        let replacements = try records.map { record -> (old: String, new: String, snapshot: String, revision: String) in
            guard let old = record["path"], let raw = record["snapshot"], let revision = record["revision"],
                  var snapshot = try? Self.object(raw), snapshot["root"] as? String == root,
                  snapshot["path"] as? String == old
            else { throw TreePlacementReview("A cached source binding could not be verified.") }
            let next = to + old.dropFirst(from.count)
            snapshot["path"] = next
            snapshot["moved_binding_stale"] = true
            return (old, next, try Self.json(snapshot), revision)
        }

        try placeTreeDirectory(id, move: move, needsReplica: records.contains { $0["revision"] != "absent" })

        try sql("BEGIN IMMEDIATE")
        do {
            for record in replacements {
                try sql("DELETE FROM remote_files WHERE identity=? AND root=? AND path=?", [identity, root, record.old])
                try sql("INSERT INTO remote_files VALUES(?,?,?,?,?)", [identity, root, record.new, record.snapshot, record.revision])
            }
            for path in [from, to] {
                try sql("DELETE FROM remote_entries WHERE identity=? AND root=? AND path>=? AND path<? AND (path=? OR path>=?)",
                        [identity, root, path, path + "0", path, path + "/"])
            }
            try invalidatePages(root:root,paths:[from,to])
            try sql("DELETE FROM remote_tree_placement WHERE id=?", [id])
            try state(id, "accepted")
            try sql("COMMIT")
        } catch {
            try? sql("ROLLBACK")
            throw error
        }
    }

    private func placeTreeDirectory(_ id: String, move: TreeMove, needsReplica: Bool) throws {
        let original = try treeLocation(root: move.root, path: move.from)
        let destination = try treeLocation(root: move.root, path: move.to)
        let unverifiable = TreePlacementReview("The local folder placement cannot be verified and needs review.")
        let sourceIdentity: String
        if let saved = try rows("SELECT source_identity FROM remote_tree_placement WHERE id=?", [id]).first?["source_identity"] {
            sourceIdentity = saved
        } else {
            guard destination.identity == nil, original.identity != nil || !needsReplica else { throw unverifiable }
            sourceIdentity = original.identity ?? ""
            // An empty identity records that this Main move has no native working folder.
            try sql("INSERT INTO remote_tree_placement(id,source_identity) VALUES(?,?)", [id, sourceIdentity])
        }

        if sourceIdentity.isEmpty {
            guard !needsReplica, original.identity == nil, destination.identity == nil else { throw unverifiable }
            return
        }
        if original.identity == sourceIdentity, destination.identity == nil {
            do { try prepareParent(destination.url) }
            catch { throw TreePlacementReview("The local destination parent could not be prepared.") }
            guard renamex_np(original.url.path, destination.url.path, UInt32(RENAME_EXCL)) == 0 else { throw unverifiable }
        }
        guard try treeDirectoryIdentity(original.url) == nil,
              try treeDirectoryIdentity(destination.url) == sourceIdentity
        else { throw unverifiable }
        for parent in Set([original.url.deletingLastPathComponent().path, destination.url.deletingLastPathComponent().path]) {
            let descriptor = open(parent, O_RDONLY | O_DIRECTORY | O_NOFOLLOW)
            guard descriptor >= 0 else { throw unverifiable }
            defer { close(descriptor) }
            guard fsync(descriptor) == 0 else { throw unverifiable }
        }
    }

    public func reviewedResolution(root: String,path: String,remote: [String:Any],localRevision: String,keepLocal: Bool) throws -> String {
        guard try !notePlacementBlocks(root: root, path: path) else {
            throw WorkspaceFailure.invalid("Review the accepted operation and its local placement before resolving the note draft.")
        }
        let current = try read(root:root,path:path)
        guard current["revision"] as? String == localRevision,remote["root"] as? String == root,remote["path"] as? String == path else { throw WorkspaceFailure.invalid("The note changed during review. Neither version was replaced.") }
        let text = current["text"] as! String
        let recovery = base.appendingPathComponent("recovery/main/review-"+UUID().uuidString+"/"+(path as NSString).lastPathComponent)
        try write(Data(text.utf8),recovery)
        try sql("BEGIN IMMEDIATE")
        do {
            try sql("UPDATE remote_ops SET state='resolved',error='Explicitly superseded by a reviewed resolution; original payload and receipt retained' WHERE identity=? AND root=? AND path=? AND state NOT IN ('accepted','resolved')", [identity,root,path])
            try sql("INSERT INTO remote_files VALUES(?,?,?,?,?) ON CONFLICT(identity,root,path) DO UPDATE SET snapshot=excluded.snapshot,revision=excluded.revision", [identity,root,path,try Self.json(remote),localRevision])
            try sql("COMMIT")
        } catch { try? sql("ROLLBACK"); throw error }
        if keepLocal {
            let id = UUID().uuidString
            _ = try enqueue(id:id,root:root,path:path,kind:"edit",text:text,expected:localRevision)
        } else { _ = try refresh(remote) }
        return recovery.path
    }
}

// Observations describe bounded directory metadata at connection time. An
// omitted folder is uncertain and must keep its normal invalidation path.
public func shallowWatchRepair(watched: [String], reported: [String], observations: [String:String], prior: [String:String]) throws -> [String] {
    let folders = Set(watched)
    guard reported.count == folders.count, Set(reported) == folders, observations.count <= 32,
          observations.allSatisfy({ folder, digest in
              folders.contains(folder) && digest.utf8.count == 64 &&
                digest.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
          }) else { throw WorkspaceFailure.invalid("Main returned an invalid shallow directory observation.") }
    return watched.filter { folder in
        guard let revision = observations[folder] else { return true }
        return prior[folder] != revision
    }
}

public struct FileWatchSource: Decodable, Equatable {
    public let collection: String
    public let folder: String

    public func contains(_ path: String) -> Bool {
        folder.isEmpty || path == folder || path.hasPrefix(folder + "/")
    }

    public var valid: Bool {
        !collection.isEmpty && collection.utf8.count <= 160 &&
            collection.utf8.allSatisfy { (48...57).contains($0) || (65...90).contains($0) || (97...122).contains($0) || $0 == 45 || $0 == 95 } &&
            RemoteStore.validPath(folder, empty: true)
    }
}

public struct FileWatchPage: Decodable {
    public struct Change: Decodable {
        public let path: String
        public let kind: String
        public let revision: Int64
        public let present: Bool
    }
    public let collection: String
    public let status: String
    public let scopeFolder: String?
    public let changes: [Change]
    public let nextCursor: String?
    public let more: Bool

    enum CodingKeys: String, CodingKey {
        case collection, status, changes, more
        case nextCursor = "next_cursor"
        case scopeFolder = "scope_folder"
    }

    public func validate(source: FileWatchSource, cursor: String) throws {
        let invalid = WorkspaceFailure.invalid("Main returned an invalid verified file change page.")
        guard source.valid, collection == source.collection, changes.count <= 32,
              scopeFolder == nil || scopeFolder == source.folder else { throw invalid }
        if status == "pending" || status == "reset" {
            guard nextCursor == nil, !more, changes.isEmpty else { throw invalid }
            return
        }
        guard status == "ready", scopeFolder == source.folder, let next = nextCursor, !next.isEmpty, next != "start", next.utf8.count <= 96,
              cursor != "start" || (!more && changes.isEmpty),
              next != cursor || (!more && changes.isEmpty) else { throw invalid }
        var previous: Int64 = 0
        for change in changes {
            guard RemoteStore.validPath(change.path), source.contains(change.path),
                  ["text", "directory", "asset"].contains(change.kind),
                  change.revision > previous else { throw invalid }
            previous = change.revision
        }
    }

    public func affectedFolders(watched: [String]) -> [String] {
        var paths = Set<String>()
        for change in changes {
            let parent = change.path.lastIndex(of: "/").map { String(change.path[..<$0]) } ?? ""
            paths.insert(parent)
            if change.kind == "directory" {
                paths.insert(change.path)
                if !change.present {
                    paths.formUnion(watched.filter { $0.hasPrefix(change.path + "/") })
                }
            }
        }
        return paths.sorted()
    }
}
