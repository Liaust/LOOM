import Darwin
import SQLite3
import XCTest
@testable import LoomWorkspaceCore

final class RemoteTreeRecoveryTests: XCTestCase {
    private let files = FileManager.default
    private let identity = "main/device-one"
    private let from = "Notes/Café"
    private let to = "Archive/Current"
    private var base: URL!

    override func setUpWithError() throws {
        base = files.temporaryDirectory.appendingPathComponent("loom-mobile-tree-" + UUID().uuidString)
        try files.createDirectory(at: base, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws { try files.removeItem(at: base) }

    private func openStore() throws -> RemoteStore { try RemoteStore(base: base, identity: identity) }

    private func stage(_ store: RemoteStore, downloaded: Bool = true) throws -> (id: String, request: [String:Any], receipt: [String:Any]) {
        if downloaded {
            let note: [String:Any] = ["root":"box","path":from + "/Idea.md","text":"replica","exists":true,"base_id":"base",
                                      "file":["file_id":"notes_file_one","relative_path":from + "/Idea.md"]]
            _ = try store.refresh(note)
        }
        let id = UUID().uuidString
        let operation = "desktop_tree_mobile_" + RemoteStore.hash(Data("device-one".utf8)).prefix(24) + "_" + id
        let hash = String(repeating: "b", count: 64)
        let request: [String:Any] = ["root":"box","from":from,"to":to,"operation_id":operation,"confirm":true,"plan_hash":hash]
        let receipt: [String:Any] = ["root":"box","from":from,"to":to,"operation_id":operation,"state":"accepted","plan_hash":hash]
        _ = try store.enqueue(id: id, root: "box", path: from, kind: "rename", target: to, directory: true)
        try store.saveRequest(id, request)
        // Model termination after committing the receipt but before placement.
        try store.recordReceipt(id, state: "placement_pending", receipt: receipt)
        return (id, request, receipt)
    }

    private func withJournal(_ work: (OpaquePointer?) -> Void) {
        var db: OpaquePointer?
        defer { sqlite3_close(db) }
        XCTAssertEqual(sqlite3_open_v2(base.appendingPathComponent("journal/remote.sqlite").path, &db, SQLITE_OPEN_READWRITE, nil), SQLITE_OK)
        work(db)
    }

    private func seedSourceIdentity(_ id: String, source: URL) {
        var metadata = stat()
        guard lstat(source.path, &metadata) == 0 else {
            XCTFail("Fixture source must exist")
            return
        }
        let expected = "\(metadata.st_dev):\(metadata.st_ino):\(metadata.st_birthtimespec.tv_sec):\(metadata.st_birthtimespec.tv_nsec)"
        withJournal { db in
            var statement: OpaquePointer?
            defer { sqlite3_finalize(statement) }
            let query = "INSERT INTO remote_tree_placement(id,source_identity) VALUES(?,?)"
            XCTAssertEqual(sqlite3_prepare_v2(db, query, -1, &statement, nil), SQLITE_OK)
            let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)
            XCTAssertEqual(sqlite3_bind_text(statement, 1, id, -1, transient), SQLITE_OK)
            XCTAssertEqual(sqlite3_bind_text(statement, 2, expected, -1, transient), SQLITE_OK)
            XCTAssertEqual(sqlite3_step(statement), SQLITE_DONE)
        }
    }

    func testReopenPlacesPendingFolderAndRemapsBindingsAndCaches() throws {
        let id: String
        do {
            let store = try openStore(), operation = try stage(store)
            id = operation.id
            try store.cachePage(root: "box", path: from, cursor: "", value: ["old":true])
            try store.cacheEntry(root: "box", path: from + "/Idea.md", value: ["old":true])
            try store.cacheEntry(root: "box", path: from + "-other/Idea.md", value: ["keep":true])
            XCTAssertNil(try store.next())
            XCTAssertThrowsError(try store.saveRequest(id, operation.request))
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "accepted")
        XCTAssertNil(try store.snapshot(root: "box", path: from + "/Idea.md"))
        XCTAssertNil(try store.cachedEntry(root: "box", path: from + "/Idea.md"))
        XCTAssertNil(try store.page(root: "box", path: from, cursor: ""))
        XCTAssertEqual(try store.cachedEntry(root: "box", path: from + "-other/Idea.md")?["keep"] as? Bool, true)
        XCTAssertEqual(try store.read(root: "box", path: to + "/Idea.md")["text"] as? String, "replica")
        XCTAssertEqual(try store.snapshot(root: "box", path: to + "/Idea.md")?["moved_binding_stale"] as? Bool, true)
        XCTAssertNil(try store.next())
    }

    func testReopenAfterRenameProvesPlacementAndExactRetryDoesNotMoveNewSource() throws {
        let (id, request, receipt): (String, [String:Any], [String:Any])
        do {
            let store = try openStore()
            (id, request, receipt) = try stage(store)
            let original = try store.fileURL(root: "box", path: from)
            let destination = try store.fileURL(root: "box", path: to)
            seedSourceIdentity(id, source: original)
            try files.createDirectory(at: destination.deletingLastPathComponent(), withIntermediateDirectories: true)
            try files.moveItem(at: original, to: destination)
            XCTAssertNotNil(try store.snapshot(root: "box", path: from + "/Idea.md"))
            XCTAssertNil(try store.next())
        }
        let store = try openStore()
        let row = try XCTUnwrap(store.operation(id))
        XCTAssertEqual(row["state"], "accepted")
        XCTAssertEqual(row["request"], try RemoteStore.json(request))
        XCTAssertEqual(row["receipt"], try RemoteStore.json(receipt))
        XCTAssertEqual(try store.read(root: "box", path: to + "/Idea.md")["text"] as? String, "replica")
        let replacement = try store.fileURL(root: "box", path: from + "/Other.md")
        try files.createDirectory(at: replacement.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("new folder".utf8).write(to: replacement)
        try store.acceptTree(id, receipt: receipt)
        XCTAssertEqual(try store.operation(id), row)
        XCTAssertEqual(try Data(contentsOf: replacement), Data("new folder".utf8))
    }

    func testReopenWithWitnessBeforeRenameCanPlaceOriginalFolder() throws {
        let id: String
        do {
            let store = try openStore()
            id = try stage(store).id
            seedSourceIdentity(id, source: try store.fileURL(root: "box", path: from))
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "accepted")
        XCTAssertEqual(try store.read(root: "box", path: to + "/Idea.md")["text"] as? String, "replica")
    }

    func testMatchingDestinationBytesWithoutDirectoryIdentityStayHeld() throws {
        let id: String
        let preserved = base.appendingPathComponent("preserved")
        do {
            let store = try openStore()
            id = try stage(store).id
            let original = try store.fileURL(root: "box", path: from)
            seedSourceIdentity(id, source: original)
            try files.moveItem(at: original, to: preserved)
            let destination = try store.fileURL(root: "box", path: to + "/Idea.md")
            try files.createDirectory(at: destination.deletingLastPathComponent(), withIntermediateDirectories: true)
            try Data("replica".utf8).write(to: destination)
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "placement_held")
        XCTAssertTrue(try store.pathMutation(root: "box", path: to + "/Other.md"))
        XCTAssertNil(try store.next())
        XCTAssertNotNil(try store.snapshot(root: "box", path: from + "/Idea.md"))
        XCTAssertNil(try store.snapshot(root: "box", path: to + "/Idea.md"))
        XCTAssertEqual(try Data(contentsOf: preserved.appendingPathComponent("Idea.md")), Data("replica".utf8))
        XCTAssertEqual(try store.read(root: "box", path: to + "/Idea.md")["text"] as? String, "replica")
    }

    func testReopenHoldsBothEndsAndDrainsIndependentWorkPastBlockedRows() throws {
        let id: String, independent = UUID().uuidString
        do {
            let store = try openStore()
            id = try stage(store).id
            _ = try store.enqueue(id: UUID().uuidString, root: "box", path: from + "/Draft.md", kind: "create", text: "saved draft", expected: "absent")
            for index in 0..<65 {
                _ = try store.enqueue(id: UUID().uuidString, root: "box", path: to.uppercased() + "/Queued-\(index)", kind: "mkdir", directory: true)
            }
            _ = try store.enqueue(id: independent, root: "box", path: "Elsewhere/Independent", kind: "mkdir", directory: true)
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "placement_held")
        XCTAssertEqual(try store.read(root: "box", path: from + "/Draft.md")["text"] as? String, "saved draft")
        XCTAssertEqual(try store.next()?["id"], independent)
        XCTAssertNil(try store.next(excluding: [independent]))
    }

    func testReopenWithoutAnyReplicaCompletesMainOnlyMove() throws {
        let id: String
        do {
            let store = try openStore()
            id = try stage(store, downloaded: false).id
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "accepted")
        XCTAssertFalse(files.fileExists(atPath: try store.fileURL(root: "box", path: to).path))
        XCTAssertNil(try store.next())
    }

    func testFailedJournalFinalizationRollsBackAndCanRecoverLocally() throws {
        let id: String
        do {
            let store = try openStore(), operation = try stage(store)
            id = operation.id
            withJournal { db in
                let trigger = """
                    CREATE TRIGGER reject_accept BEFORE UPDATE OF state ON remote_ops
                    WHEN NEW.state='accepted' BEGIN SELECT RAISE(ABORT, 'fixture interruption'); END
                    """
                XCTAssertEqual(sqlite3_exec(db, trigger, nil, nil, nil), SQLITE_OK)
            }
            XCTAssertThrowsError(try store.acceptTree(id, receipt: operation.receipt))
            XCTAssertEqual(try store.operation(id)?["state"], "placement_pending")
            XCTAssertEqual(try store.operation(id)?["receipt"], try RemoteStore.json(operation.receipt))
            XCTAssertNotNil(try store.snapshot(root: "box", path: from + "/Idea.md"))
            XCTAssertNil(try store.snapshot(root: "box", path: to + "/Idea.md"))
            XCTAssertEqual(try store.read(root: "box", path: to + "/Idea.md")["text"] as? String, "replica")
            XCTAssertNil(try store.next())
            withJournal { db in
                XCTAssertEqual(sqlite3_exec(db, "DROP TRIGGER reject_accept", nil, nil, nil), SQLITE_OK)
            }
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "accepted")
        XCTAssertNil(try store.snapshot(root: "box", path: from + "/Idea.md"))
        XCTAssertEqual(try store.snapshot(root: "box", path: to + "/Idea.md")?["moved_binding_stale"] as? Bool, true)
    }

    func testTerminalLegacyRowsStayAsRecordedOnReopen() throws {
        let id: String, receipt: [String:Any]
        do {
            let store = try openStore(), operation = try stage(store)
            (id, receipt) = (operation.id, operation.receipt)
            try store.recordReceipt(id, state: "accepted", receipt: receipt)
        }
        do {
            let store = try openStore()
            XCTAssertEqual(try store.operation(id)?["state"], "accepted")
            XCTAssertEqual(try store.read(root: "box", path: from + "/Idea.md")["text"] as? String, "replica")
            try store.recordReceipt(id, state: "placement_held", receipt: receipt, error: "Prior hold")
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "placement_held")
        XCTAssertEqual(try store.operation(id)?["error"], "Prior hold")
        try store.acceptTree(id, receipt: receipt)
        XCTAssertEqual(try store.operation(id)?["error"], "Prior hold")
        XCTAssertEqual(try store.read(root: "box", path: from + "/Idea.md")["text"] as? String, "replica")
    }
}
