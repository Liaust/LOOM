import XCTest
import SQLite3
import CryptoKit
@testable import LoomWorkspaceCore

final class WorkspaceStoreTests: XCTestCase {
    private var root: URL!
    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("loom-mobile-" + UUID().uuidString)
    }
    override func tearDownWithError() throws { try FileManager.default.removeItem(at: root) }

    func testSaveReopenAndIdempotency() throws {
        var store: WorkspaceStore? = try WorkspaceStore(base: root)
        _ = try store!.create("Notes/First.md", directory: false, text: "first", id: UUID().uuidString)
        let note = try store!.read("Notes/First.md"), operation = UUID().uuidString
        let saved = try store!.save("Notes/First.md", text: "second", expected: note["revision"] as! String, id: operation)
        XCTAssertEqual(saved["source_state"] as? String, "local_only")
        _ = try store!.save("Notes/First.md", text: "second", expected: note["revision"] as! String, id: operation)
        let third = try store!.save("Notes/First.md", text: "third", expected: saved["revision"] as! String, id: UUID().uuidString)
        let replay = try store!.save("Notes/First.md", text: "second", expected: note["revision"] as! String, id: operation)
        XCTAssertEqual(replay["text"] as? String, "second")
        XCTAssertEqual(try store!.read("Notes/First.md")["revision"] as? String, third["revision"] as? String)
        XCTAssertThrowsError(try store!.save("Notes/First.md", text: "different", expected: note["revision"] as! String, id: operation))
        store = nil
        store = try WorkspaceStore(base: root)
        XCTAssertEqual(try store!.read("Notes/First.md")["text"] as? String, "third")
        XCTAssertThrowsError(try store!.save("Notes/First.md", text: "stale", expected: note["revision"] as! String, id: UUID().uuidString))
        XCTAssertEqual(try store!.read("Notes/First.md")["text"] as? String, "third")
    }

    func testFolderMoveRemovalAndRecovery() throws {
        let store = try WorkspaceStore(base: root)
        _ = try store.create("Notes/Research", directory: true, text: "", id: UUID().uuidString)
        _ = try store.create("Notes/Research/Idea.md", directory: false, text: "preserve me", id: UUID().uuidString)
        let revision = try store.entry("Notes/Research")["revision"] as! String
        _ = try store.move("Notes/Research", to: "Documents/Research", expected: revision, id: UUID().uuidString)
        XCTAssertEqual(try store.read("Documents/Research/Idea.md")["text"] as? String, "preserve me")
        let removal = UUID().uuidString
        _ = try store.remove("Documents/Research", expected: try store.entry("Documents/Research")["revision"] as! String, id: removal)
        XCTAssertThrowsError(try store.read("Documents/Research/Idea.md"))
        XCTAssertEqual(try store.recoveryEntries().count, 1)
        _ = try store.restore(removal)
        XCTAssertEqual(try store.read("Documents/Research/Idea.md")["text"] as? String, "preserve me")
    }

    func testPathAndCollisionRefusal() throws {
        let store = try WorkspaceStore(base: root)
        for path in ["../escape.md", "/absolute.md", "Notes/../escape.md", "Notes//a.md", "Notes/\\a.md"] {
            XCTAssertThrowsError(try store.create(path, directory: false, text: "", id: UUID().uuidString))
        }
        _ = try store.create("Notes/Name.md", directory: false, text: "original", id: UUID().uuidString)
        XCTAssertThrowsError(try store.create("Notes/name.md", directory: false, text: "replacement", id: UUID().uuidString))
        try FileManager.default.createSymbolicLink(atPath: root.appendingPathComponent("working/Notes/link").path, withDestinationPath: root.path)
        XCTAssertThrowsError(try store.read("Notes/link/journal/workspace.sqlite"))
        XCTAssertEqual(try store.read("Notes/Name.md")["text"] as? String, "original")
        XCTAssertThrowsError(try store.validateRoot("box"))
    }

    func testSessionAndLocalSearchSurviveRestart() throws {
        let store = try WorkspaceStore(base: root)
        _ = try store.create("Notes/Alpha.md", directory: false, text: "unique passage", id: UUID().uuidString)
        try store.saveSession(["theme": "coffee-cream", "active": "tab1"])
        XCTAssertEqual(try store.session()["active"] as? String, "tab1")
        XCTAssertEqual((try store.search("Alpha", contents: false)["items"] as? [[String: Any]])?.count, 1)
        XCTAssertEqual((try store.search("passage", contents: true)["items"] as? [[String: Any]])?.count, 1)
        XCTAssertEqual((try store.search("passage", contents: false)["items"] as? [[String: Any]])?.count, 0)
        _ = try store.create("Notes/Nested", directory: true, text: "", id: UUID().uuidString)
        _ = try store.create("Notes/Nested/Alpha.md", directory: false, text: "shared passage", id: UUID().uuidString)
        let scoped = try store.search("Alpha", contents: false, folder: "Notes/Nested")["items"] as? [[String:Any]]
        XCTAssertEqual(scoped?.compactMap { $0["path"] as? String }, ["Notes/Nested/Alpha.md"])
        XCTAssertThrowsError(try store.search("Alpha", contents: false, folder: "../Notes"))
    }

    func testAttachmentImportPreservesSourceAndKeepsBothNames() throws {
        let store = try WorkspaceStore(base: root)
        let source = root.appendingPathComponent("fixture.png"), bytes = Data([0, 1, 255, 0, 42])
        try bytes.write(to: source)
        let first = try store.importFile(source, folder: "Notes"), second = try store.importFile(source, folder: "Notes")
        XCTAssertEqual(first["path"] as? String, "Notes/fixture.png")
        XCTAssertEqual(second["path"] as? String, "Notes/fixture 2.png")
        XCTAssertEqual(try Data(contentsOf: source), bytes)
        XCTAssertEqual(try Data(contentsOf: store.url("Notes/fixture.png")), bytes)
        XCTAssertEqual(try Data(contentsOf: store.url("Notes/fixture 2.png")), bytes)
    }

    func testPreparedPayloadRecoversAfterTerminationWithoutOverwritingNewerWork() throws {
        var store: WorkspaceStore? = try WorkspaceStore(base: root)
        _ = try store!.create("Notes/Interrupted.md", directory: false, text: "original", id: UUID().uuidString)
        let before = try store!.read("Notes/Interrupted.md")["revision"] as! String
        let canonicalRoot = store!.base
        store = nil
        let id = UUID().uuidString, payload = Data("recovered edit".utf8)
        try payload.write(to: canonicalRoot.appendingPathComponent("payloads/" + id))
        var database: OpaquePointer?
        XCTAssertEqual(sqlite3_open(canonicalRoot.appendingPathComponent("journal/workspace.sqlite").path, &database), SQLITE_OK)
        let after = SHA256.hash(data: payload).map { String(format: "%02x", $0) }.joined()
        let sql = "INSERT INTO operations VALUES('\(id)','test','save','Notes/Interrupted.md','','\(before)','\(after)','prepared','2026-11-13T12:00:00Z')"
        XCTAssertEqual(sqlite3_exec(database, sql, nil, nil, nil), SQLITE_OK)
        sqlite3_close(database)
        store = try WorkspaceStore(base: canonicalRoot)
        XCTAssertEqual(try store!.read("Notes/Interrupted.md")["text"] as? String, "recovered edit")
        store = nil
        XCTAssertEqual(sqlite3_open(canonicalRoot.appendingPathComponent("journal/workspace.sqlite").path, &database), SQLITE_OK)
        let conflictID = UUID().uuidString
        try payload.write(to: canonicalRoot.appendingPathComponent("payloads/" + conflictID))
        XCTAssertEqual(sqlite3_exec(database, "INSERT INTO operations VALUES('\(conflictID)','test','save','Notes/Interrupted.md','','stale','\(after)','prepared','2026-11-13T12:00:01Z')", nil, nil, nil), SQLITE_OK)
        sqlite3_close(database)
        try Data("newer external edit".utf8).write(to: canonicalRoot.appendingPathComponent("working/Notes/Interrupted.md"))
        store = try WorkspaceStore(base: canonicalRoot)
        XCTAssertEqual(try store!.read("Notes/Interrupted.md")["text"] as? String, "newer external edit")
        XCTAssertEqual((try store!.status()["held"] as? [[String: String]])?.count, 1)
        XCTAssertEqual(try Data(contentsOf: canonicalRoot.appendingPathComponent("payloads/" + conflictID)), payload)
    }
}
