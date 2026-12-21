import SQLite3
import XCTest
@testable import LoomWorkspaceCore

final class RemoteNotePlacementTests: XCTestCase {
    private let files = FileManager.default
    private let identity = "fixture/phone"
    private let root = "box:box_team"
    private let boxID = "box_team"
    private let source = "Notes/Idea.md"
    private let destination = "Archive/Idea.md"
    private var base: URL!

    override func setUpWithError() throws {
        base = files.temporaryDirectory.appendingPathComponent("loom-mobile-note-" + UUID().uuidString)
        try files.createDirectory(at: base, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws { try files.removeItem(at: base) }

    private func openStore() throws -> RemoteStore { try RemoteStore(base: base, identity: identity) }

    private func note(_ path: String, text: String = "original", baseID: String = "old-base", directory: Bool = false, exists: Bool = true) -> [String:Any] {
        var file: [String:Any] = ["file_id":"notes_file_fixture", "collection_id":"fixture_collection", "relative_path":path]
        if directory { file["entry_kind"] = "directory" }
        if !exists { file["deleted"] = true }
        return ["root":root,"path":path,"file":file,"text":text,"base_id":baseID,"exists":exists,
                "hash":"sha256:" + RemoteStore.hash(Data(text.utf8)),"generation":"filesystem:fixture"]
    }

    private typealias Exchange = (id: String, request: [String:Any], receipt: [String:Any])

    private func stage(_ store: RemoteStore, id: String = UUID().uuidString, kind: String = "rename", path: String? = nil, target: String? = nil,
                       directory: Bool = false, metadata: Bool = false, text: String = "",
                       originalBase: String = "old-base", resultText: String = "original") throws -> Exchange {
        let path = path ?? source, target = kind == "rename" ? (target ?? destination) : ""
        let expected = kind == "edit" ? RemoteStore.hash(Data("original".utf8)) : kind == "mkdir" ? "absent" : ""
        _ = try store.enqueue(id:id, root:root, path:path, kind:kind, text:text, target:target, directory:directory, expected:expected)
        let prefix = metadata ? "desktop_action_mobile_" : "desktop_mobile_"
        let operation = prefix + RemoteStore.hash(Data("phone".utf8)).prefix(24) + "_" + id
        var request: [String:Any] = ["root":root,"path":path,"box_id":boxID,"operation_id":operation,
                                     "file_id":"notes_file_fixture","base_id":originalBase,"generation":"filesystem:fixture",
                                     "kind":kind == "mkdir" ? "edit" : kind]
        if metadata { request["_route"] = "actions" }
        else { request["text"] = text; request["directory"] = directory }
        if kind == "rename" { request["target"] = target }
        let result = note(target.isEmpty ? path : target, text:resultText, baseID:"new-base", directory:directory, exists:kind != "delete")
        var receipt: [String:Any] = ["root":root,"operation_id":operation,"box_id":boxID,"state":"accepted"]
        if metadata { for key in ["file","path","base_id","generation"] { receipt[key] = result[key] } }
        else { receipt["note"] = result }
        try store.validateNoteRequest(id, request:request, boxID:boxID)
        try store.saveRequest(id, request)
        return (id, request, receipt)
    }

    private func sql(_ statement: String) throws {
        var database: OpaquePointer?
        defer { sqlite3_close(database) }
        let opened = sqlite3_open_v2(base.appendingPathComponent("journal/remote.sqlite").path, &database, SQLITE_OPEN_READWRITE, nil)
        XCTAssertEqual(opened, SQLITE_OK)
        XCTAssertEqual(sqlite3_exec(database, statement, nil, nil, nil), SQLITE_OK)
    }

    private func interruptBindingCommit() throws {
        try sql("CREATE TRIGGER interrupt_binding BEFORE INSERT ON remote_files BEGIN SELECT RAISE(ABORT, 'fixture interruption'); END")
    }

    func testReopenPlacesExactSavedReceiptBeforeAnyMoveAndDoesNotReplay() throws {
        let exchange: Exchange
        do {
            let store = try openStore()
            _ = try store.refresh(note(source))
            exchange = try stage(store)
            try store.cachePage(root:root, path:"Notes", cursor:"", value:["cached":true])
            try store.cacheEntry(root:root, path:source, value:["cached":true])
            try store.cacheEntry(root:root, path:destination, value:["cached":true])
            // Stop after journaling Main's reply, before writing placement evidence.
            try store.recordReceipt(exchange.id, state:"placement_pending", receipt:exchange.receipt)
            XCTAssertNil(try store.next())
            XCTAssertTrue(try store.pathMutation(root:root, path:destination))
            XCTAssertFalse(try store.refresh(note(destination, text:"stale page")))
            XCTAssertThrowsError(try store.saveRequest(exchange.id, exchange.request))
            try store.state(exchange.id, "queued", error:"late network failure")
            try store.recordReceipt(exchange.id, state:"held", receipt:["state":"held"])
            XCTAssertEqual(try store.operation(exchange.id)?["receipt"], try RemoteStore.json(exchange.receipt))
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "accepted")
        XCTAssertNil(try store.snapshot(root:root, path:source))
        XCTAssertEqual(try store.read(root:root, path:destination)["text"] as? String, "original")
        XCTAssertEqual(try store.snapshot(root:root, path:destination)?["base_id"] as? String, "new-base")
        XCTAssertNil(try store.page(root:root, path:"Notes", cursor:""))
        XCTAssertNil(try store.cachedEntry(root:root, path:source))
        XCTAssertNil(try store.cachedEntry(root:root, path:destination))
        _ = try store.refresh(note(source, text:"new copy"))
        try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID)
        XCTAssertEqual(try store.read(root:root, path:source)["text"] as? String, "new copy")
        XCTAssertNil(try store.next())
    }

    func testFreshReverseMoveKeepsRejectedReceiptAndPlacesOverVerifiedAbsence() throws {
        let store = try openStore()
        _ = try store.refresh(note(source))
        var oldDestination = note(destination, text:"retained", baseID:"previous-target")
        var oldFile = try XCTUnwrap(oldDestination["file"] as? [String:Any])
        oldFile["file_id"] = "previous_destination"
        oldDestination["file"] = oldFile
        _ = try store.refresh(oldDestination)
        let rejected = try stage(store)
        var conflict = rejected.receipt
        conflict.removeValue(forKey:"note")
        conflict["state"] = "conflict"
        conflict["reason"] = "destination exists"
        try store.recordReceipt(rejected.id, state:"conflict", receipt:conflict, error:"destination exists")
        var absent = note(destination, text:"", baseID:"absent", exists:false)
        XCTAssertThrowsError(try store.observeMoveDestination(root:root,path:destination,note:absent))
        XCTAssertEqual(try store.read(root:root,path:destination)["text"] as? String,"retained")
        absent["file"] = oldFile
        try store.observeMoveDestination(root:root,path:destination,note:absent)
        let recovery = base.appendingPathComponent("recovery/main")
        let saved = try XCTUnwrap(files.contentsOfDirectory(at:recovery,includingPropertiesForKeys:nil).first)
        XCTAssertEqual(try Data(contentsOf:saved.appendingPathComponent("Idea.md")),Data("retained".utf8))

        let retrying = try store.rejectedFileRenames(root:root,path:source,target:destination)
        XCTAssertEqual(retrying,[rejected.id])
        let retryID = UUID().uuidString
        try store.enqueueFileRename(id:retryID,root:root,path:source,target:destination,expected:"",retrying:retrying)
        let renewed = try stage(store,id:retryID)
        XCTAssertEqual(try store.next()?["id"],retryID)
        try store.accept(renewed.id,receipt:renewed.receipt,boxID:boxID)
        XCTAssertEqual(try store.operation(renewed.id)?["state"],"accepted")
        XCTAssertEqual(try store.operation(rejected.id)?["receipt"],try RemoteStore.json(conflict))
        XCTAssertEqual(try store.operation(rejected.id)?["error"],"destination exists")
        XCTAssertEqual(try store.read(root:root,path:destination)["text"] as? String,"original")
        XCTAssertNil(try store.snapshot(root:root,path:source))
    }

    func testRecoveryAfterMoveAndRolledBackBindingTransaction() throws {
        let exchange: Exchange
        do {
            let store = try openStore()
            _ = try store.refresh(note(source))
            exchange = try stage(store)
            try interruptBindingCommit()
            XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
            XCTAssertEqual(try store.operation(exchange.id)?["state"], "placement_pending")
            XCTAssertNotNil(try store.snapshot(root:root, path:source))
            XCTAssertNil(try store.snapshot(root:root, path:destination))
            XCTAssertThrowsError(try store.read(root:root, path:source))
            XCTAssertEqual(try store.read(root:root, path:destination)["text"] as? String, "original")
            try sql("DROP TRIGGER interrupt_binding")
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "accepted")
        XCTAssertNil(try store.snapshot(root:root, path:source))
        XCTAssertEqual(try store.snapshot(root:root, path:destination)?["base_id"] as? String, "new-base")
        XCTAssertNil(try store.next())
    }

    func testReplacementWithIdenticalDestinationBytesRequiresReview() throws {
        let exchange: Exchange
        let preserved = base.appendingPathComponent("preserved-original")
        do {
            let store = try openStore()
            _ = try store.refresh(note(source))
            exchange = try stage(store)
            try interruptBindingCommit()
            XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
            let placed = try store.fileURL(root:root, path:destination)
            try files.moveItem(at: placed, to:preserved)
            try Data("original".utf8).write(to: placed)
            try sql("DROP TRIGGER interrupt_binding")
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "placement_held")
        XCTAssertEqual(try store.operation(exchange.id)?["receipt"], try RemoteStore.json(exchange.receipt))
        XCTAssertNotNil(try store.snapshot(root:root, path:source))
        XCTAssertNil(try store.snapshot(root:root, path:destination))
        XCTAssertEqual(try Data(contentsOf: preserved), Data("original".utf8))
        XCTAssertEqual(try store.read(root:root, path:destination)["text"] as? String, "original")
        XCTAssertNil(try store.next())
    }

    func testMergedEditRecoversPlacedBytesAndRetainsPriorDraft() throws {
        let exchange: Exchange
        do {
            let store = try openStore()
            _ = try store.refresh(note(source))
            exchange = try stage(store, kind:"edit", text:"my draft", resultText:"my draft plus merged content")
            try interruptBindingCommit()
            XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
            XCTAssertEqual(try store.operation(exchange.id)?["state"], "placement_pending")
            XCTAssertEqual(try store.read(root:root, path:source)["text"] as? String, "my draft plus merged content")
            try sql("DROP TRIGGER interrupt_binding")
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "accepted")
        XCTAssertEqual(try store.snapshot(root:root, path:source)?["base_id"] as? String, "new-base")
        let retained = base.appendingPathComponent("recovery/main/note-" + exchange.id + "/previous")
        XCTAssertEqual(try Data(contentsOf: retained), Data("my draft".utf8))
        XCTAssertNil(try store.next())
    }

    func testPlacementHoldsPendingDestinationDraftAndAliasedParent() throws {
        for alias in [false, true] {
            let store = try RemoteStore(base:base.appendingPathComponent(alias ? "case" : "draft"), identity:identity)
            _ = try store.refresh(note(source))
            let exchange = try stage(store)
            let occupiedPath = alias ? "archive/Other.md" : destination
            if alias { _ = try store.refresh(note(occupiedPath, text:"keep")) }
            else { _ = try store.enqueue(id:UUID().uuidString, root:root, path:occupiedPath, kind:"create", text:"keep", expected:"absent") }
            XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
            XCTAssertEqual(try store.operation(exchange.id)?["state"], "placement_held")
            XCTAssertEqual(try store.read(root:root, path:source)["text"] as? String, "original")
            XCTAssertEqual(try store.read(root:root, path:occupiedPath)["text"] as? String, "keep")
            XCTAssertNil(try store.next())
        }
    }

    func testMetadataRetainsOriginalReceiptAndMarksMovedNoteBindingStale() throws {
        let store = try openStore()
        // Metadata and content routes can use different base IDs for the same file.
        _ = try store.refresh(note(source))
        let exchange = try stage(store, metadata:true, originalBase:"metadata-base")
        var wrong = exchange.receipt
        wrong["box_id"] = "box_other"
        XCTAssertThrowsError(try store.acceptMetadata(exchange.id, receipt:wrong, boxID:boxID))
        wrong = exchange.receipt; wrong["generation"] = "filesystem:other"
        XCTAssertThrowsError(try store.acceptMetadata(exchange.id, receipt:wrong, boxID:boxID))
        try store.acceptMetadata(exchange.id, receipt:exchange.receipt, boxID:boxID)
        XCTAssertEqual(try store.operation(exchange.id)?["receipt"], try RemoteStore.json(exchange.receipt))
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "accepted")
        XCTAssertEqual(try store.read(root:root, path:destination)["text"] as? String, "original")
        XCTAssertEqual(try store.snapshot(root:root, path:destination)?["moved_binding_stale"] as? Bool, true)
        XCTAssertNil(try store.snapshot(root:root, path:source))
    }

    func testMetadataWithoutReplicaOnlyChangesJournalAndCache() throws {
        let store = try openStore()
        let exchange = try stage(store, kind:"delete", metadata:true, resultText:"")
        try store.cacheEntry(root:root, path:source, value:["kind":"file"])
        try store.acceptMetadata(exchange.id, receipt:exchange.receipt, boxID:boxID)
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "accepted")
        XCTAssertEqual(try store.operation(exchange.id)?["receipt"], try RemoteStore.json(exchange.receipt))
        XCTAssertNil(try store.snapshot(root:root, path:source))
        XCTAssertNil(try store.cachedEntry(root:root, path:source))
        XCTAssertThrowsError(try store.read(root:root, path:source))
    }

    func testCorruptRequestAndStaleBindingPreserveLocalDraft() throws {
        let store = try openStore()
        _ = try store.refresh(note(source, baseID:"different-local-base"))
        let exchange = try stage(store, kind:"edit", text:"my draft", resultText:"Main merged text")
        try sql("UPDATE remote_ops SET request='{' WHERE id='\(exchange.id)'")
        XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
        XCTAssertEqual(try store.operation(exchange.id)?["receipt"], "")
        XCTAssertEqual(try store.operation(exchange.id)?["request"], "{")
        // Restore the exact transmitted request. Main accepted that base, but
        // the cached binding is newer and cannot be replaced by its reply.
        let raw = try RemoteStore.json(exchange.request)
        try sql("UPDATE remote_ops SET request='\(raw)' WHERE id='\(exchange.id)'")
        XCTAssertThrowsError(try store.accept(exchange.id, receipt:exchange.receipt, boxID:boxID))
        XCTAssertEqual(try store.operation(exchange.id)?["state"], "placement_held")
        XCTAssertEqual(try store.operation(exchange.id)?["receipt"], try RemoteStore.json(exchange.receipt))
        XCTAssertEqual(try store.snapshot(root:root, path:source)?["base_id"] as? String, "different-local-base")
        XCTAssertEqual(try store.read(root:root, path:source)["text"] as? String, "my draft")
        XCTAssertNil(try store.next())
    }

    func testEmptyDirectoryCreateAndDeleteKeepLocalIdentity() throws {
        let folder = "Notes/Empty"
        let store = try openStore()
        let create = try stage(store, kind:"mkdir", path:folder, directory:true, resultText:"")
        try store.accept(create.id, receipt:create.receipt, boxID:boxID)
        let location = try store.fileURL(root:root, path:folder)
        XCTAssertEqual(try files.contentsOfDirectory(atPath:location.path), [])
        let delete = try stage(store, kind:"delete", path:folder, directory:true, originalBase:"new-base", resultText:"")
        try store.accept(delete.id, receipt:delete.receipt, boxID:boxID)
        XCTAssertEqual(try store.operation(delete.id)?["state"], "accepted")
        XCTAssertFalse(files.fileExists(atPath:location.path))
        XCTAssertNil(try store.snapshot(root:root, path:folder))
        let retained = base.appendingPathComponent("recovery/main/note-" + delete.id + "/previous")
        XCTAssertEqual(try files.contentsOfDirectory(atPath:retained.path), [])
    }

    func testParentCreateResumesExactRequestAndKeepsPreparedChildBytes() throws {
        let folder = "Notes/Offline Folder", child = folder + "/Child.md"
        let parent: Exchange
        let childID = UUID().uuidString
        let otherID = UUID().uuidString
        do {
            let store = try openStore()
            parent = try stage(store, kind:"mkdir", path:folder, directory:true, resultText:"")
            _ = try store.enqueue(id:childID,root:root,path:child,kind:"create",text:"saved phone draft",expected:"absent")
            _ = try store.enqueue(id:otherID,root:"box",path:child,kind:"create",text:"independent Box",expected:"absent")
            try store.cachePage(root:root,path:"Independent",cursor:"",value:["kept":true])
            try store.cachePage(root:"box",path:folder,cursor:"",value:["other":true])
            XCTAssertEqual(try store.next(excluding:[parent.id])?["id"], otherID)
        }
        let store = try openStore()
        XCTAssertEqual(try store.next()?["id"], parent.id)
        XCTAssertEqual(try store.operation(parent.id)?["request"], try RemoteStore.json(parent.request))
        try store.accept(parent.id,receipt:parent.receipt,boxID:boxID)
        XCTAssertEqual(try store.operation(parent.id)?["state"], "accepted")
        XCTAssertEqual(try store.next()?["id"], childID)
        XCTAssertEqual(try store.read(root:root,path:child)["text"] as? String, "saved phone draft")
        XCTAssertEqual(try store.read(root:"box",path:child)["text"] as? String, "independent Box")
        XCTAssertEqual(try store.page(root:root,path:"Independent",cursor:"")?["kept"] as? Bool, true)
        XCTAssertEqual(try store.page(root:"box",path:folder,cursor:"")?["other"] as? Bool, true)
    }

    func testHeldParentBlocksChildMoveDestinationAndLeavesSiblingEligible() throws {
        let store = try openStore()
        let parent = try stage(store, kind:"mkdir", path:"Notes/Target", directory:true, resultText:"")
        let blocked = UUID().uuidString, independent = UUID().uuidString
        _ = try store.enqueue(id:blocked,root:root,path:source,kind:"rename",target:"Notes/Target/Idea.md")
        _ = try store.enqueue(id:independent,root:root,path:"Notes/Target sibling",kind:"mkdir",directory:true,expected:"absent")
        try store.state(parent.id, "held")
        XCTAssertEqual(try store.next()?["id"], independent)
        XCTAssertNil(try store.next(excluding:[independent]))
        XCTAssertEqual(try store.operation(blocked)?["state"], "queued")
        try store.state(parent.id, "queued")
        try store.accept(parent.id,receipt:parent.receipt,boxID:boxID)
        XCTAssertEqual(try store.operation(parent.id)?["state"], "accepted")
        XCTAssertEqual(try store.next()?["id"], blocked)
    }

    func testMissingPlacementEvidenceCannotCompleteDirectoryCreation() throws {
        let folder = "Notes/New"
        let id: String
        do {
            let store = try openStore()
            let exchange = try stage(store, kind:"mkdir", path:folder, directory:true, resultText:"")
            id = exchange.id
            try store.recordReceipt(id, state:"placement_pending", receipt:exchange.receipt)
            try sql("INSERT INTO remote_note_placement VALUES ('\(id)', '{\"version\":1}')")
        }
        let store = try openStore()
        XCTAssertEqual(try store.operation(id)?["state"], "placement_held")
        XCTAssertNil(try store.snapshot(root:root, path:folder))
        XCTAssertFalse(files.fileExists(atPath: try store.fileURL(root:root, path:folder).path))
        XCTAssertNil(try store.next())
    }
}
