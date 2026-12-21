import XCTest
import CryptoKit
@testable import LoomWorkspaceCore

final class AppearanceStoreTests: XCTestCase {
    func testRealPrivatePackWhenSupplied() throws {
        guard let path=ProcessInfo.processInfo.environment["LOOM_PRIVATE_APPEARANCE_FIXTURE"] else { throw XCTSkip("Private assets are not test fixtures in the repository.") }
        let root=FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at:root) }
        let result=try AppearanceStore(base:root).importFile(URL(fileURLWithPath:path))
        XCTAssertFalse(((result["pack"] as! [String:Any])["variants"] as! [Any]).isEmpty)
    }
    private func fixture(_ svg: String = "<svg xmlns=\"http://www.w3.org/2000/svg\"><path d=\"M0 0\"/></svg>") throws -> (URL,URL,[String:Any]) {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at:root,withIntermediateDirectories:true)
        addTeardownBlock { try? FileManager.default.removeItem(at:root) }
        let bytes=Data(svg.utf8),name=SHA256.hash(data:bytes).map({String(format:"%02x",$0)}).joined()+".svg", id=UUID().uuidString.lowercased()
        let pack:[String:Any] = ["schema":1,"id":id,"version":"example","variants":[["family":"Example","highContrast":false,"colors":["editor.background":"#112233"],"tokens":[]]],"files":[:],"products":[:],"assets":[name]]
        let input:[String:Any] = ["schema":1,"kind":"loom-private-appearance","pack":pack,"assets":[name:bytes.base64EncodedString()]]
        let file=root.appendingPathComponent("private.json")
        try JSONSerialization.data(withJSONObject:input).write(to:file)
        return (root,file,input)
    }
    func testPrivateImportAndReopen() throws {
        let (root,file,_) = try fixture(),owner=AppearanceStore(base:root)
        let result=try owner.importFile(file),pack=result["pack"] as! [String:Any]
        XCTAssertNotNil(pack["id"]); XCTAssertEqual((try AppearanceStore(base:root).status()["pack"] as! [String:Any])["id"] as? String,pack["id"] as? String)
        XCTAssertTrue(FileManager.default.fileExists(atPath:file.path))
        XCTAssertFalse(FileManager.default.fileExists(atPath:root.appendingPathComponent("working").path))
    }
    func testBundledPackAppliesPreferencesOnlyOnFirstInstall() throws {
        let (root,file,input) = try fixture()
        var preset = input
        preset["preferences"] = ["family":"Example","accent":"Pink"]
        try JSONSerialization.data(withJSONObject:preset).write(to:file)
        let store = AppearanceStore(base:root)
        XCTAssertTrue(try store.status()["pack"] is NSNull)
        let first = try store.status(bundledPack:file)
        XCTAssertEqual((first["preferences"] as? [String:String])?["accent"],"Pink")
        let currentID = try XCTUnwrap((first["pack"] as? [String:Any])?["id"] as? String)
        let reopened = try AppearanceStore(base:root).status(bundledPack:file)
        XCTAssertNil(reopened["preferences"])
        XCTAssertEqual((reopened["pack"] as? [String:Any])?["id"] as? String,currentID)
    }
    func testInvalidHashKeepsCurrentPack() throws {
        let (root,file,input) = try fixture(),owner=AppearanceStore(base:root)
        let old=(try owner.importFile(file)["pack"] as! [String:Any])["id"] as! String
        var changed=input; let names=(input["pack"] as! [String:Any])["assets"] as! [String]
        changed["assets"]=[names[0]:Data("different".utf8).base64EncodedString()]
        try JSONSerialization.data(withJSONObject:changed).write(to:file)
        XCTAssertThrowsError(try owner.importFile(file))
        XCTAssertEqual((try owner.status()["pack"] as! [String:Any])["id"] as? String,old)
    }
    func testLocalGradientReferencesAreSafeData() throws {
        let (root,file,_) = try fixture("<svg xmlns=\"http://www.w3.org/2000/svg\"><defs><linearGradient id=\"paint\"/></defs><path fill=\"url(#paint)\"/></svg>")
        XCTAssertNotNil(try AppearanceStore(base:root).importFile(file)["pack"])
    }
    func testExecutableSVGAndTraversalRefused() throws {
        for svg in ["<svg onload=\"alert(1)\"/>","<svg><script>bad</script></svg>","<svg><image href=\"https://example.com/a\"/></svg>"] {
            let (root,file,_) = try fixture(svg); XCTAssertThrowsError(try AppearanceStore(base:root).importFile(file))
        }
        let (root,file,input)=try fixture(); var changed=input,pack=input["pack"] as! [String:Any]
        pack["assets"]=["../outside.svg"];changed["pack"]=pack;changed["assets"]=["../outside.svg":""]
        try JSONSerialization.data(withJSONObject:changed).write(to:file)
        XCTAssertThrowsError(try AppearanceStore(base:root).importFile(file))
    }
}
