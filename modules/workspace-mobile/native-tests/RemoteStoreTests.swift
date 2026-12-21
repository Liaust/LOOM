import XCTest
@testable import LoomWorkspaceCore

final class RemoteStoreTests: XCTestCase {
    private var root: URL!
    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("loom-mobile-remote-" + UUID().uuidString)
        try FileManager.default.createDirectory(at:root,withIntermediateDirectories:true)
    }
    override func tearDownWithError() throws { try FileManager.default.removeItem(at:root) }
    private func note(_ text: String, base: String = "base-one") -> [String:Any] {
        ["root":"box","path":"Notes/Idea.md","text":text,"exists":true,"base_id":base,"generation":"filesystem:one","hash":"sha256:" + RemoteStore.hash(Data(text.utf8)),"file":["file_id":"notes_file_one","collection_id":"fixture_collection","relative_path":"Notes/Idea.md"]]
    }
    private func editRequest(_ id: String, text: String, base: String = "base-one") -> [String:Any] {
        let prefix = "desktop_mobile_" + RemoteStore.hash(Data("device-one".utf8)).prefix(24) + "_"
        return ["root":"box", "path":"Notes/Idea.md", "operation_id":prefix + id, "file_id":"notes_file_one",
                "base_id":base, "generation":"filesystem:one", "kind":"edit", "text":text, "directory":false]
    }

    private func editReceipt(_ request: [String:Any], note: [String:Any]) -> [String:Any] {
        var receipt: [String:Any] = ["root":"box", "state":"accepted", "note":note]
        receipt["operation_id"] = request["operation_id"]
        return receipt
    }

    func testSearchCachedTextStaysInTheSelectedRootAndFolder() throws {
        let store = try RemoteStore(base:root,identity:"fixture/one")
        for (box,path) in [("box","Notes/Idea.md"),("box","NotesElsewhere/Idea.md"),("box:other","Notes/Idea.md")] {
            var record = note("unique passage")
            record["root"] = box
            record["path"] = path
            _ = try store.refresh(record)
        }
        let result = try store.searchCachedText(root:"box",folder:"Notes",query:"passage")
        XCTAssertEqual(result["origin"] as? String,"downloaded")
        XCTAssertEqual(result["complete"] as? Bool,false)
        XCTAssertEqual((result["items"] as? [[String:Any]])?.compactMap { $0["path"] as? String },["Notes/Idea.md"])
    }

    func testWorkJournalSurvivesRestartWithoutReplayingToAnotherDevice() throws {
        let reply = UUID().uuidString
        let payload: [String:Any] = ["kind":"answer","question_id":"Q5","text":"Friday","request_id":reply]
        let close = UUID().uuidString
        var local: RemoteStore? = try RemoteStore(base:root,identity:"main/one")
        try local?.cacheWork("tasks/T7",data:["id":"T7","version":4])
        try local?.queueWork("tasks/T7/notes",method:"POST",body:payload)
        try local?.queueWork("tasks/T7",method:"PATCH",body:["request_id":close,"status":"done","if_version":4])
        local = nil
        let other = try RemoteStore(base:root,identity:"main/two")
        XCTAssertTrue(try other.workPending().isEmpty)
        XCTAssertNil(try other.cachedWork("tasks/T7"))
        let reopened = try RemoteStore(base:root,identity:"main/one")
        XCTAssertTrue(try reopened.allPending().isEmpty)
        XCTAssertEqual(try reopened.cachedWork("tasks/T7")?["version"] as? Int,4)
        try reopened.queueWork("tasks/T7/notes",method:"POST",body:payload)
        XCTAssertThrowsError(try reopened.queueWork("tasks/T7/notes",method:"POST",body:payload.merging(["text":"Tuesday"]){_,new in new}))
        XCTAssertThrowsError(try reopened.queueWork("tasks/T7/../notes",method:"POST",body:payload))
        XCTAssertThrowsError(try reopened.queueWork("tasks/T7",method:"PATCH",body:["request_id":close,"title":"edit","if_version":4]))
        XCTAssertEqual(try reopened.workPending().compactMap{$0["id"]},[reply, close])
        try reopened.holdWork(reply,message:"Question changed")
        try reopened.finishWork(close)
        try reopened.finishWork(reply)
        try reopened.clearWorkCache()
        XCTAssertNil(try reopened.cachedWork("tasks/T7"))
        let row = try XCTUnwrap(reopened.workPending().first)
        XCTAssertEqual(row["state"], "held")
        XCTAssertEqual(try RemoteStore.object(row["body"]!)["text"] as? String,"Friday")
        try reopened.finishWork(reply,held:true)
        XCTAssertTrue(try reopened.workPending().isEmpty)
    }

    func testCorrectedEditReleasesOnlyDefinitivelyRefusedVersion() throws {
        let store = try RemoteStore(base:root,identity:"main/device")
        let path = "Notes/Idea.md"
        _ = try store.refresh(note("original"))
        let refused = UUID().uuidString, corrected = UUID().uuidString, later = UUID().uuidString
        let original = try XCTUnwrap(try store.read(root:"box",path:path)["revision"] as? String)
        _ = try store.enqueue(id:refused,root:"box",path:path,kind:"edit",text:"first",expected:original)
        try store.saveRequest(refused,editRequest(refused,text:"first"))
        let local = try XCTUnwrap(try store.read(root:"box",path:path)["revision"] as? String)
        _ = try store.enqueue(id:corrected,root:"box",path:path,kind:"edit",text:"corrected",expected:local)
        XCTAssertEqual(try store.next()?["id"],refused)
        try store.holdRefusedEdit(refused,error:"Invalid request")
        XCTAssertEqual(try store.next()?["id"],corrected)
        XCTAssertEqual(try store.refusedEditText(refused),"first")
        XCTAssertEqual(try store.refusedEditHistory().first?["id"],refused)

        try store.saveRequest(corrected,editRequest(corrected,text:"corrected"))
        let revised = try XCTUnwrap(try store.read(root:"box",path:path)["revision"] as? String)
        _ = try store.enqueue(id:later,root:"box",path:path,kind:"edit",text:"later",expected:revised)
        XCTAssertEqual(try store.next()?["id"],corrected)
        XCTAssertNil(try store.next(excluding:[corrected]))
    }

    func testHeldUploadLeavesBytesAndLetsIndependentUploadProceed() throws {
        let store = try RemoteStore(base:root,identity:"main/device")
        let denied = UUID().uuidString, good = UUID().uuidString
        let staging = root.appendingPathComponent("uploads")
        try FileManager.default.createDirectory(at:staging,withIntermediateDirectories:true)
        let bytes = Data("staged attachment".utf8)
        let source = staging.appendingPathComponent("denied.txt")
        try bytes.write(to:source)
        _ = try store.enqueue(id:denied,root:"box",path:"Notes/denied.txt",kind:"upload",
                              text:try RemoteStore.json(["staging":source.path]))
        _ = try store.enqueue(id:good,root:"box",path:"Notes/good.txt",kind:"upload")
        XCTAssertEqual(try store.next(category:"uploads")?["id"],denied)
        try store.state(denied,"held",error:"Denied")
        XCTAssertEqual(try store.next(category:"uploads")?["id"],good)
        XCTAssertEqual(try Data(contentsOf:store.retainedCopy(denied,root:"box")),bytes)
    }

    func testVerifiedReconnectKeepsDraftAndOfflinePagesAcrossRestartAndReset() throws {
        var store: RemoteStore? = try RemoteStore(base:root,identity:"main/device-one")
        let source = try JSONDecoder().decode(FileWatchSource.self,from:Data(#"{"collection":"fixture","folder":"Notes"}"#.utf8))
        func page(_ raw: String, _ cursor: String) throws -> FileWatchPage {
            let result = try JSONDecoder().decode(FileWatchPage.self,from:Data(raw.utf8))
            try result.validate(source:source,cursor:cursor)
            return result
        }
        let baseline = try page(#"{"collection":"fixture","scope_folder":"Notes","status":"ready","changes":[],"next_cursor":"one","more":false}"#,"start")
        try store!.applyWatchPage(root:"box",source:source,cursor:"start",page:baseline,watched:["Notes"],baseline:[])
        _ = try store!.refresh(note("canonical"))
        let id = UUID().uuidString
        _ = try store!.enqueue(id:id,root:"box",path:"Notes/Idea.md",kind:"edit",text:"offline draft",expected:RemoteStore.hash(Data("canonical".utf8)))
        try store!.saveRequest(id,editRequest(id,text:"offline draft"))
        for box in ["box","box:second"] {
            try store!.cachePage(root:box,path:"Notes",cursor:"",value:["entries":[["name":"Idea.md"]]])
        }
        try store!.cachePage(root:"box",path:"Notes/Closed",cursor:"",value:["entries":[]])
        let replay = try page(#"{"collection":"fixture","scope_folder":"Notes","status":"ready","changes":[{"path":"Notes/Idea.md","kind":"text","revision":2,"present":false},{"path":"Notes/Moved.md","kind":"text","revision":3,"present":true}],"next_cursor":"two","more":false}"#,"one")
        try store!.applyWatchPage(root:"box",source:source,cursor:"one",page:replay,watched:["Notes"],baseline:[])
        store = nil
        store = try RemoteStore(base:root,identity:"main/device-one")
        XCTAssertEqual(try store!.watchPosition(root:"box",source:source),"two")
        XCTAssertNil(try store!.watchPosition(root:"box:second",source:source))
        XCTAssertEqual(try store!.page(root:"box",path:"Notes",cursor:"")?["stale"] as? Bool,true)
        XCTAssertNil(try store!.page(root:"box:second",path:"Notes",cursor:"")?["stale"])
        XCTAssertNil(try store!.page(root:"box",path:"Notes/Closed",cursor:"")?["stale"])
        XCTAssertEqual(try store!.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"offline draft")
        XCTAssertEqual(try store!.operation(id)?["request"],try RemoteStore.json(editRequest(id,text:"offline draft")))
        let reset = try page(#"{"collection":"fixture","status":"reset","changes":[],"more":false}"#,"two")
        try store!.applyWatchPage(root:"box",source:source,cursor:"two",page:reset,watched:["Notes"],baseline:["Notes"])
        XCTAssertNil(try store!.watchPosition(root:"box",source:source))
        XCTAssertNotNil(try store!.page(root:"box",path:"Notes",cursor:""))
        XCTAssertEqual(try store!.page(root:"box",path:"Notes/Closed",cursor:"")?["stale"] as? Bool,true)
        XCTAssertThrowsError(try page(#"{"collection":"fixture","scope_folder":"Notes","status":"ready","changes":[{"path":"Elsewhere/N.md","kind":"text","revision":4,"present":true}],"next_cursor":"foreign","more":false}"#,"two"))
    }

    func testShallowReconnectInvalidatesOnlyUncertainOrChangedWatchedPages() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        let watched = ["Team/From", "Team/Quiet", "Team/To", "Team/Uncertain"]
        let prior = ["Team/From":String(repeating:"a",count:64),"Team/Quiet":String(repeating:"b",count:64),
                     "Team/To":String(repeating:"c",count:64),"Team/Uncertain":String(repeating:"d",count:64)]
        XCTAssertEqual(try shallowWatchRepair(watched:watched,reported:watched,observations:prior,prior:prior),[])
        for folder in watched + ["Team/Closed"] {
            try store.cachePage(root:"box",path:folder,cursor:"",value:["entries":[["name":"retained"]]])
        }
        try store.cachePage(root:"box:other",path:"Team/To",cursor:"",value:["entries":[]])
        _ = try store.refresh(note("canonical"))
        let draft = UUID().uuidString
        _ = try store.enqueue(id:draft,root:"box",path:"Notes/Idea.md",kind:"edit",text:"local draft",expected:RemoteStore.hash(Data("canonical".utf8)))
        try store.saveRequest(draft,editRequest(draft,text:"local draft"))
        let observations = ["Team/From":String(repeating:"e",count:64),"Team/Quiet":prior["Team/Quiet"]!,
                            "Team/To":String(repeating:"f",count:64)]
        let repair = try shallowWatchRepair(watched:watched,reported:watched,observations:observations,prior:prior)
        XCTAssertEqual(repair,["Team/From","Team/To","Team/Uncertain"])
        try store.markWatchPages(root:"box",folders:repair)
        for folder in repair {
            let page = try store.page(root:"box",path:folder,cursor:"")
            XCTAssertEqual(page?["stale"] as? Bool,true)
            XCTAssertEqual((page?["entries"] as? [[String:String]])?.first?["name"],"retained")
        }
        XCTAssertNil(try store.page(root:"box",path:"Team/Quiet",cursor:"")?["stale"])
        XCTAssertNil(try store.page(root:"box",path:"Team/Closed",cursor:"")?["stale"])
        XCTAssertNil(try store.page(root:"box:other",path:"Team/To",cursor:"")?["stale"])
        XCTAssertEqual(try store.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"local draft")
        XCTAssertEqual(try store.operation(draft)?["request"],try RemoteStore.json(editRequest(draft,text:"local draft")))
        XCTAssertThrowsError(try shallowWatchRepair(watched:watched,reported:watched,observations:["External":String(repeating:"a",count:64)],prior:prior))
    }

    func testOfflineEditsRetainExactRequestAndSuccessorAcrossReopen() throws {
        var store: RemoteStore? = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store!.refresh(note("original"))
        let first = UUID().uuidString, second = UUID().uuidString
        let revision = try store!.read(root:"box",path:"Notes/Idea.md")["revision"] as! String
        _ = try store!.enqueue(id:first,root:"box",path:"Notes/Idea.md",kind:"edit",text:"first",expected:revision)
        let request = editRequest(first, text: "first")
        try store!.saveRequest(first,request)
        _ = try store!.enqueue(id:second,root:"box",path:"Notes/Idea.md",kind:"edit",text:"second",expected:RemoteStore.hash(Data("first".utf8)))
        XCTAssertFalse(try store!.refresh(note("remote replacement")))
        store = nil; store = try RemoteStore(base:root,identity:"main/device-one")
        XCTAssertEqual(try store!.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"second")
        XCTAssertEqual(try store!.next()?["id"],first)
        var changed = request; changed["base_id"] = "new-base"
        XCTAssertThrowsError(try store!.saveRequest(first,changed))
        try store!.accept(first,receipt:editReceipt(request, note: note("first",base:"base-two")))
        XCTAssertEqual(try store!.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"second")
        XCTAssertEqual(try store!.next()?["id"],second)
        XCTAssertEqual(try store!.snapshot(root:"box",path:"Notes/Idea.md")?["base_id"] as? String,"base-two")
        let next = editRequest(second, text: "second", base: "base-two")
        try store!.saveRequest(second,next)
        try store!.accept(second,receipt:editReceipt(next, note: note("second",base:"base-three")))
        XCTAssertEqual(try store!.sourceState(root:"box",path:"Notes/Idea.md"),"accepted")
        XCTAssertEqual(try store!.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"second")
    }
    func testConflictAndOtherDeviceCannotOverwritePendingBytes() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store.refresh(note("original"))
        let id = UUID().uuidString
        _ = try store.enqueue(id:id,root:"box",path:"Notes/Idea.md",kind:"edit",text:"my pending edit",expected:RemoteStore.hash(Data("original".utf8)))
        try store.recordReceipt(id,state:"conflict",receipt:["state":"conflict"])
        XCTAssertNil(try store.next())
        XCTAssertFalse(try store.refresh(note("remote edit")))
        XCTAssertEqual(try store.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"my pending edit")
        let other = try RemoteStore(base:root,identity:"main/device-two")
        XCTAssertTrue(try other.allPending().isEmpty)
        XCTAssertThrowsError(try other.read(root:"box",path:"Notes/Idea.md"))
        XCTAssertEqual(try store.sourceState(root:"box",path:"Notes/Idea.md"),"conflict")
    }
    func testRemotePathsAndReceiptsAreBoundToActualResource() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        for path in ["../escape","/absolute","Notes/../escape","Notes\\escape"] { XCTAssertThrowsError(try store.fileURL(root:"box",path:path)) }
        _ = try store.refresh(note("original"))
        let id = UUID().uuidString
        _ = try store.enqueue(id:id,root:"box",path:"Notes/Idea.md",kind:"edit",text:"next",expected:RemoteStore.hash(Data("original".utf8)))
        let request: [String:Any] = ["root":"box","path":"Notes/Idea.md","operation_id":"desktop_mobile_"+id,"file_id":"notes_file_one"]
        try store.saveRequest(id,request)
        XCTAssertThrowsError(try store.accept(id,receipt:["state":"accepted","operation_id":"other","note":note("replacement")]))
        XCTAssertEqual(try store.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"next")
        XCTAssertEqual(try store.allPending().count,1)
    }
    func testUnchangedRefreshDoesNotGenerateAnotherFileChange() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        XCTAssertTrue(try store.refresh(note("original")))
        XCTAssertFalse(try store.refresh(note("original",base:"new-binding")))
        XCTAssertEqual(try store.snapshot(root:"box",path:"Notes/Idea.md")?["base_id"] as? String,"new-binding")
    }
    func testReviewedResolutionRetainsOldPayloadAndUsesFreshOperation() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store.refresh(note("original")); let id = UUID().uuidString
        _ = try store.enqueue(id:id,root:"box",path:"Notes/Idea.md",kind:"edit",text:"my saved edit",expected:RemoteStore.hash(Data("original".utf8)))
        try store.recordReceipt(id,state:"conflict",receipt:["state":"conflict"])
        let retained = try store.reviewedResolution(root:"box",path:"Notes/Idea.md",remote:note("other version",base:"fresh-base"),localRevision:RemoteStore.hash(Data("my saved edit".utf8)),keepLocal:true)
        XCTAssertEqual(try String(contentsOfFile:retained,encoding:.utf8),"my saved edit")
        XCTAssertEqual(try store.operation(id)?["state"],"resolved")
        XCTAssertNotEqual(try store.next()?["id"],id)
        XCTAssertEqual(try store.snapshot(root:"box",path:"Notes/Idea.md")?["base_id"] as? String,"fresh-base")
        XCTAssertEqual(try store.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"my saved edit")
    }
    func testServerMergeHoldsUnmergedSuccessorAndPreservesLatestText() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store.refresh(note("original")); let first = UUID().uuidString,second = UUID().uuidString
        _ = try store.enqueue(id:first,root:"box",path:"Notes/Idea.md",kind:"edit",text:"first",expected:RemoteStore.hash(Data("original".utf8)))
        let request = editRequest(first, text: "first")
        try store.saveRequest(first,request)
        _ = try store.enqueue(id:second,root:"box",path:"Notes/Idea.md",kind:"edit",text:"second",expected:RemoteStore.hash(Data("first".utf8)))
        try store.accept(first,receipt:editReceipt(request, note: note("first plus Main addition", base:"merged")))
        XCTAssertEqual(try store.operation(second)?["state"],"held")
        XCTAssertNil(try store.next())
        XCTAssertEqual(try store.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"second")
    }
    func testNoteReceiptRequiresExactDurableIntentAndResult() throws {
        let cases = ["missing-file", "missing-generation", "missing-operation", "missing-base", "wrong-device",
                     "wrong-kind", "wrong-text", "wrong-directory", "numeric-exists", "wrong-root", "wrong-box",
                     "wrong-generation", "wrong-result-path", "wrong-relative-path", "wrong-hash", "metadata-route"]
        for variant in cases {
            let store = try RemoteStore(base: root.appendingPathComponent(variant), identity: "main/device-one")
            _ = try store.refresh(note("original"))
            let id = UUID().uuidString
            _ = try store.enqueue(id:id, root:"box", path:"Notes/Idea.md", kind:"edit", text:"next", expected:RemoteStore.hash(Data("original".utf8)))
            var request = editRequest(id, text: "next"), result = note("next", base:"result-base")
            switch variant {
            case "missing-file": request.removeValue(forKey: "file_id"); result["file"] = [:] as [String:String]
            case "missing-generation": request.removeValue(forKey: "generation"); result.removeValue(forKey: "generation")
            case "missing-operation": request.removeValue(forKey: "operation_id")
            case "missing-base": request.removeValue(forKey: "base_id")
            case "wrong-device": request["operation_id"] = "desktop_mobile_other_" + id
            case "wrong-kind": request["kind"] = "delete"
            case "wrong-text": request["text"] = "other"
            case "wrong-directory": request["directory"] = true
            case "numeric-exists": result["exists"] = 1
            case "wrong-generation": result["generation"] = "filesystem:other"
            case "wrong-result-path": result["path"] = "Other/Idea.md"
            case "wrong-relative-path": result["file"] = ["file_id":"notes_file_one", "collection_id":"fixture_collection", "relative_path":"Another/Idea.md"]
            case "wrong-hash": result["hash"] = "sha256:other"
            case "metadata-route": request["_route"] = "actions"
            default: break
            }
            var receipt = editReceipt(request, note: result)
            if variant == "missing-operation" { receipt.removeValue(forKey: "operation_id") }
            if variant == "wrong-root" { receipt["root"] = "box:box_other" }
            if variant == "wrong-box" { receipt["box_id"] = "box_other" }
            try store.saveRequest(id, request)
            let before = try store.operation(id)
            XCTAssertThrowsError(try store.accept(id, receipt:receipt, boxID:"box_personal"), variant)
            XCTAssertEqual(try store.operation(id), before, variant)
            XCTAssertEqual(try store.read(root:"box", path:"Notes/Idea.md")["text"] as? String, "next", variant)
        }
    }

    func testLegacyPersonalReceiptIsImmutableAfterAcceptance() throws {
        let store = try RemoteStore(base: root, identity: "main/device-one")
        var original = note("original"); original["generation"] = "legacy-membership"
        _ = try store.refresh(original)
        let id = UUID().uuidString
        _ = try store.enqueue(id:id, root:"box", path:"Notes/Idea.md", kind:"edit", text:"next", expected:RemoteStore.hash(Data("original".utf8)))
        var request = editRequest(id, text:"next"); request["generation"] = "legacy-membership"
        request.removeValue(forKey:"directory")
        try store.validateNoteRequest(id, request:request, boxID:"box_personal")
        try store.saveRequest(id, request)
        var result = note("next", base:"result-base"); result["generation"] = "legacy-membership"
        let receipt = editReceipt(request, note:result)
        try store.accept(id, receipt:receipt, boxID:"box_personal")
        let accepted = try store.operation(id)
        XCTAssertEqual(accepted?["state"], "accepted")
        XCTAssertEqual(accepted?["request"], try RemoteStore.json(request))
        XCTAssertEqual(accepted?["receipt"], try RemoteStore.json(receipt))
        try store.state(id, "held", error:"late failure")
        try store.recordReceipt(id, state:"pending", receipt:["state":"pending"])
        XCTAssertThrowsError(try store.saveRequest(id, request))
        XCTAssertThrowsError(try store.accept(id, receipt:editReceipt(request, note:note("competing"))))
        try store.accept(id, receipt:receipt)
        XCTAssertEqual(try store.operation(id), accepted)
        XCTAssertNil(try store.next())
    }

    func testQueuedFolderMoveLocksDescendantsAcrossReopen() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store.enqueue(id:UUID().uuidString,root:"box",path:"Notes",kind:"rename",target:"Archive",directory:true)
        let reopened = try RemoteStore(base:root,identity:"main/device-one")
        XCTAssertTrue(try reopened.pathMutation(root:"box",path:"Notes/Idea.md"))
        XCTAssertTrue(try reopened.pathMutation(root:"box",path:"Archive/new.md"))
        XCTAssertFalse(try reopened.pathMutation(root:"other",path:"Notes/Idea.md"))
    }
    func testPendingPathSafetyIsNotLimitedToFirstThousandOperations() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        for index in 0..<1001 { _ = try store.enqueue(id:UUID().uuidString,root:"box",path:"Queued/\(index)",kind:"mkdir",directory:true) }
        _ = try store.enqueue(id:UUID().uuidString,root:"box",path:"Notes",kind:"rename",target:"Archive",directory:true)
        XCTAssertEqual(try store.allPending().count,1002)
        XCTAssertTrue(try store.pathMutation(root:"box",path:"Archive/new.md"))
        XCTAssertNil(try store.allPending().first?["text"])
    }
    func testMoveValidationRejectsSelfAndCaseAliasesBeforeEnqueue() throws {
        for target in ["Notes/Idea.md","notes/idea.MD","../outside.md","/absolute.md"] {
            XCTAssertThrowsError(try RemoteStore.validateMove(from:"Notes/Idea.md",to:target))
        }
        XCTAssertNoThrow(try RemoteStore.validateMove(from:"Notes/Idea.md",to:"Notes/New folder/Idea.md"))
    }
    func testExactRejectedSelfMoveResolvesAcrossReopenWithoutLosingHistoryOrSuccessor() throws {
        var store: RemoteStore? = try RemoteStore(base:root,identity:"main/device-one")
        _ = try store!.refresh(note("original"))
        let id = UUID().uuidString, successor = UUID().uuidString
        // This is a historical request produced before native move validation.
        _ = try store!.enqueue(id:id,root:"box",path:"Notes/Idea.md",kind:"rename",target:"Notes/Idea.md")
        let request: [String:Any] = ["root":"box","path":"Notes/Idea.md","target":"Notes/Idea.md","kind":"rename","operation_id":"desktop_mobile_"+id,"file_id":"notes_file_one"]
        let receipt: [String:Any] = ["root":"box","state":"held","operation_id":request["operation_id"]!,"reason":"rename requires a distinct non-alias destination"]
        try store!.saveRequest(id,request)
        try store!.recordReceipt(id,state:"held",receipt:receipt,error:receipt["reason"] as! String)
        _ = try store!.enqueue(id:successor,root:"box",path:"Notes/Idea.md",kind:"edit",text:"newer saved draft",expected:RemoteStore.hash(Data("original".utf8)))
        XCTAssertNil(try store!.next())
        XCTAssertTrue(try store!.pathMutation(root:"box",path:"Notes/Idea.md"))
        store = nil; store = try RemoteStore(base:root,identity:"main/device-one")
        let old = try XCTUnwrap(store!.operation(id))
        XCTAssertEqual(old["state"],"resolved")
        XCTAssertNotEqual(old["state"],"accepted")
        XCTAssertEqual(old["request"],try RemoteStore.json(request))
        XCTAssertEqual(old["receipt"],try RemoteStore.json(receipt))
        XCTAssertEqual(try store!.read(root:"box",path:"Notes/Idea.md")["text"] as? String,"newer saved draft")
        XCTAssertEqual(try store!.next()?["id"],successor)
        XCTAssertFalse(try store!.pathMutation(root:"box",path:"Notes/Idea.md"))
        XCTAssertFalse(try store!.resolveUnchangedMove(id))
    }
    func testSelfMoveRecoveryRefusesUnprovenOrDifferentOperations() throws {
        let store = try RemoteStore(base:root,identity:"main/device-one")
        for variant in ["other-id","other-root","other-reason","other-target","case-alias","accepted","placement_held","missing-receipt","directory"] {
            let id = UUID().uuidString, path = "Notes/\(variant).md"
            let target = variant == "other-target" ? "Archive/\(variant).md" : variant == "case-alias" ? path.uppercased() : path
            _ = try store.enqueue(id:id,root:"box",path:path,kind:"rename",target:target,directory:variant == "directory")
            let request: [String:Any] = ["root":"box","path":path,"target":target,"kind":"rename","operation_id":"desktop_mobile_"+id]
            try store.saveRequest(id,request)
            let receipt: [String:Any] = ["root":variant == "other-root" ? "other" : "box","state":variant == "accepted" ? "accepted" : "held","operation_id":variant == "other-id" ? "other" : request["operation_id"]!,"reason":variant == "other-reason" ? "source changed" : "rename requires a distinct non-alias destination"]
            if variant == "missing-receipt" { try store.state(id,"held") }
            else { try store.recordReceipt(id,state:variant == "placement_held" ? "placement_held" : variant == "accepted" ? "accepted" : "held",receipt:receipt) }
            let before = try store.operation(id)
            XCTAssertFalse(try store.resolveUnchangedMove(id),variant)
            XCTAssertEqual(try store.operation(id),before,variant)
        }
    }

    private func treeExchange(_ id: String, root: String = "box", from: String = "Notes/Old", to: String = "Notes/New") -> (request: [String:Any], receipt: [String:Any]) {
        let operation = "desktop_tree_mobile_" + RemoteStore.hash(Data("device-one".utf8)).prefix(24) + "_" + id
        let hash = String(repeating: "b", count: 64)
        return (["root":root,"from":from,"to":to,"operation_id":operation,"confirm":true,"plan_hash":hash],
                ["root":root,"from":from,"to":to,"operation_id":operation,"state":"accepted","plan_hash":hash,"entries":2,"bytes":8])
    }

    func testStorageEditAndFolderMoveRetainOwnerAcrossRestart() throws {
        var store = try RemoteStore(base:root,identity:"main/device-one")
        let path = "Notes/Idea.md", owner = "box_personal", id = UUID().uuidString
        var original = note("old"); original["root"] = "storage"
        _ = try store.refresh(original)
        _ = try store.enqueue(id:id,root:"storage",path:path,kind:"edit",text:"next",expected:RemoteStore.hash(Data("old".utf8)))
        var request = editRequest(id,text:"next"); request["root"] = "storage"
        XCTAssertThrowsError(try store.validateNoteRequest(id,request:request,boxID:owner))
        request["box_id"] = owner
        try store.validateNoteRequest(id,request:request,boxID:owner)
        try store.saveRequest(id,request)
        var next = note("next",base:"base-two"); next["root"] = "storage"
        var receipt = editReceipt(request,note:next); receipt["root"] = "storage"; receipt["box_id"] = "box_other"
        XCTAssertThrowsError(try store.accept(id,receipt:receipt,boxID:owner))
        receipt["box_id"] = owner
        store = try RemoteStore(base:root,identity:"main/device-one")
        try store.accept(id,receipt:receipt,boxID:owner)
        XCTAssertEqual(try store.operation(id)?["state"],"accepted")

        let moveID = UUID().uuidString
        _ = try store.enqueue(id:moveID,root:"storage",path:"Notes",kind:"rename",target:"Filed",directory:true)
        var exchange = treeExchange(moveID,root:"storage",from:"Notes",to:"Filed")
        exchange.request["box_id"] = owner
        try store.validateTreeRequest(moveID,request:exchange.request,boxID:owner)
        try store.saveRequest(moveID,exchange.request)
        XCTAssertThrowsError(try store.acceptTree(moveID,receipt:exchange.receipt,boxID:owner))
        exchange.receipt["box_id"] = owner
        store = try RemoteStore(base:root,identity:"main/device-one")
        try store.acceptTree(moveID,receipt:exchange.receipt,boxID:owner)
        XCTAssertEqual(try store.operation(moveID)?["state"],"accepted")
        XCTAssertEqual(try store.read(root:"storage",path:"Filed/Idea.md")["text"] as? String,"next")
    }

    func testTreeAcceptsCollectionRelativeSummaryForNestedMove() throws {
        let store = try RemoteStore(base: root, identity: "main/device-one")
        let box = "box:box_team", from = "Collections/Notes/Old", to = "Collections/Archive/New"
        let id = UUID().uuidString
        var downloaded = note("original")
        downloaded["root"] = box
        downloaded["path"] = from + "/Idea.md"
        _ = try store.refresh(downloaded)
        _ = try store.enqueue(id: id, root: box, path: from, kind: "rename", target: to, directory: true)
        var exchange = treeExchange(id, root: box, from: from, to: to)
        exchange.receipt["from"] = "Notes/Old"
        exchange.receipt["to"] = "Archive/New"
        exchange.receipt["box_id"] = "box_team"
        try store.saveRequest(id, exchange.request)
        try store.acceptTree(id, receipt: exchange.receipt)
        XCTAssertEqual(try store.operation(id)?["state"], "accepted")
        XCTAssertEqual(try store.operation(id)?["receipt"], try RemoteStore.json(exchange.receipt))
        XCTAssertNil(try store.snapshot(root: box, path: from + "/Idea.md"))
        let moved = try XCTUnwrap(store.snapshot(root: box, path: to + "/Idea.md"))
        XCTAssertEqual(moved["moved_binding_stale"] as? Bool, true)
        XCTAssertEqual((moved["file"] as? [String:Any])?["file_id"] as? String, "notes_file_one")
        XCTAssertEqual(try store.read(root: box, path: to + "/Idea.md")["text"] as? String, "original")
    }

    func testTreeRejectsUnboundReceiptsAndUnconfirmedRequests() throws {
        let store = try RemoteStore(base: root, identity: "main/device-one")
        for variant in ["missing-request", "missing-id", "unconfirmed", "numeric-confirm", "request-direction",
                        "receipt-direction", "unrelated-suffix", "hash", "root", "box", "state", "other-device", "non-directory"] {
            let id = UUID().uuidString, from = "Notes/\(variant)/Old", to = "Archive/\(variant)/New"
            var exchange = treeExchange(id, from: from, to: to)
            if variant == "missing-id" { exchange.request.removeValue(forKey: "operation_id"); exchange.receipt.removeValue(forKey: "operation_id") }
            if variant == "unconfirmed" { exchange.request["confirm"] = false }
            if variant == "numeric-confirm" { exchange.request["confirm"] = 1 }
            if variant == "request-direction" { exchange.request["from"] = to }
            if variant == "receipt-direction" { exchange.receipt["from"] = to }
            if variant == "unrelated-suffix" { exchange.receipt["from"] = "Old"; exchange.receipt["to"] = "New" }
            if variant == "hash" { exchange.receipt["plan_hash"] = String(repeating: "a", count: 64) }
            if variant == "root" { exchange.receipt["root"] = "box:box_other" }
            if variant == "box" { exchange.receipt["box_id"] = "box_other" }
            if variant == "state" { exchange.receipt["state"] = "preview" }
            if variant == "other-device" {
                let operation = "desktop_tree_mobile_" + RemoteStore.hash(Data("device-two".utf8)).prefix(24) + "_" + id
                exchange.request["operation_id"] = operation
                exchange.receipt["operation_id"] = operation
            }
            _ = try store.enqueue(id: id, root: "box", path: from, kind: "rename", target: to, directory: variant != "non-directory")
            if variant != "missing-request" { try store.saveRequest(id, exchange.request) }
            let before = try store.operation(id)
            XCTAssertThrowsError(try store.acceptTree(id, receipt: exchange.receipt, boxID: "box_personal"), variant)
            XCTAssertEqual(try store.operation(id), before, variant)
        }
    }

    func testTreeHoldsPendingDescendantsAndLocalDestinationCollisions() throws {
        let store = try RemoteStore(base: root, identity: "main/device-one")
        for variant in ["pending-source", "pending-target", "pending-alias", "occupied-target", "aliased-parent"] {
            let id = UUID().uuidString, from = "\(variant)/Old", to = "\(variant)/Archive/New"
            var downloaded = note("source")
            downloaded["path"] = from + "/Idea.md"
            _ = try store.refresh(downloaded)
            _ = try store.enqueue(id: id, root: "box", path: from, kind: "rename", target: to, directory: true)
            let exchange = treeExchange(id, from: from, to: to)
            try store.saveRequest(id, exchange.request)
            var occupied: URL?
            if variant.hasPrefix("pending") {
                let folder = variant == "pending-source" ? from : variant == "pending-alias" ? to.lowercased() : to
                _ = try store.enqueue(id: UUID().uuidString, root: "box", path: folder + "/Draft.md", kind: "create", text: "saved draft", expected: "absent")
                occupied = try store.fileURL(root: "box", path: folder + "/Draft.md")
            } else {
                let folder = variant == "aliased-parent" ? "\(variant)/archive/New" : to
                occupied = try store.fileURL(root: "box", path: folder + "/Local.md")
                let path = try XCTUnwrap(occupied)
                try FileManager.default.createDirectory(at: path.deletingLastPathComponent(), withIntermediateDirectories: true)
                try Data("saved draft".utf8).write(to: path)
            }
            XCTAssertThrowsError(try store.acceptTree(id, receipt: exchange.receipt), variant)
            XCTAssertEqual(try store.operation(id)?["state"], "placement_held", variant)
            XCTAssertEqual(try store.operation(id)?["receipt"], try RemoteStore.json(exchange.receipt), variant)
            XCTAssertEqual(try store.read(root: "box", path: from + "/Idea.md")["text"] as? String, "source", variant)
            XCTAssertEqual(try Data(contentsOf: XCTUnwrap(occupied)), Data("saved draft".utf8), variant)
        }
    }
}
