import Foundation
import XCTest
@testable import LoomWorkspaceCore

final class InboxTests: XCTestCase {
    func testInboxDraftAndOutboxSurviveReopenAndStayWithPairing() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at:base) }
        let id = UUID().uuidString.lowercased()
        do {
            let store = try RemoteStore(base:base,identity:"fixture/pairing-one")
            try store.queueInbox(id,["id":id,"content":"One message","root":"box","box_id":"box_fixture"],
                                 draft:["root":"box","box_id":"box_fixture","content":""])
            XCTAssertEqual(try store.pendingInbox().count,1)
        }
        let reopened = try RemoteStore(base:base,identity:"fixture/pairing-one")
        XCTAssertEqual(try reopened.pendingInbox().first?["id"] as? String,id)
        XCTAssertEqual(try reopened.inboxRecord("draft")?["box_id"] as? String,"box_fixture")
        let unpaired = try RemoteStore(base:base,identity:"fixture/pairing-two")
        XCTAssertTrue(try unpaired.pendingInbox().isEmpty)
        XCTAssertNil(try unpaired.inboxRecord("draft"))
        try reopened.finishInbox(id)
        XCTAssertTrue(try reopened.pendingInbox().isEmpty)
    }

    func testTaskSheetCannotSubmitOrClearTheNote() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at:base) }
        let store = try RemoteStore(base:base,identity:"paired")
        try store.saveInbox("draft",["content":"private","attachments":[["id":"note"]]])
        try store.saveInbox("draft:task",["content":"unfinished task"])
        XCTAssertTrue(try store.pendingInbox().isEmpty)
        for title in ["first","second"] {
            let id = UUID().uuidString.lowercased()
            try store.queueInbox(id,["id":id,"taskTitle":title],draft:["content":""],taskSheet:true)
        }
        let reopened = try RemoteStore(base:base,identity:"paired")
        XCTAssertEqual(try reopened.pendingInbox().compactMap { $0["taskTitle"] as? String },["first","second"])
        let note = try reopened.inboxRecord("draft")
        XCTAssertEqual(note?["content"] as? String,"private")
        XCTAssertEqual((note?["attachments"] as? [[String:String]])?.first?["id"],"note")
        XCTAssertEqual(try reopened.inboxRecord("draft:task")?["content"] as? String,"")
    }

    func testSharePublishesAnOrderedDraftWithOriginalFileNames() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at:base) }
        let working = base.appendingPathComponent(".staging")
        try FileManager.default.createDirectory(at:working,withIntermediateDirectories:true)
        let sample = base.appendingPathComponent("sample.pdf")
        try Data("fixture".utf8).write(to:sample)
        var share = InboxShare()
        share.text = "https://example.test/"
        share.files = [try InboxShare.copy(sample,to:working),try InboxShare.copy(sample,to:working)]
        try share.publish(staging:working,into:base)
        let published = base.appendingPathComponent(share.id)
        let read = try InboxShare.read(from:published)
        XCTAssertEqual(read.text,share.text)
        XCTAssertEqual(read.files.map(\.name),["sample.pdf","sample.pdf"])
        XCTAssertNotEqual(read.files[0].id,read.files[1].id)
        for file in read.files {
            XCTAssertEqual(try Data(contentsOf:published.appendingPathComponent(file.id).appendingPathComponent(file.name)),Data("fixture".utf8))
        }
    }
}
