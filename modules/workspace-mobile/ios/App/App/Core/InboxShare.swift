import Foundation

/// A Share extension handoff is a local draft. It contains no endpoint, Box or credentials.
public struct InboxShare: Codable {
    public struct Attachment: Codable {
        public let id: String
        public let name: String
    }

    public let id: String
    public var text: String
    public var files: [Attachment]

    public init() {
        id = UUID().uuidString.lowercased()
        text = ""
        files = []
    }

    public static func location() -> URL? {
        guard let group = Bundle.main.object(forInfoDictionaryKey:"LoomInboxAppGroup") as? String,
              group.hasPrefix("group."),!group.contains("$"),
              let container = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier:group)
        else { return nil }
        return container.appendingPathComponent("InboxShares",isDirectory:true)
    }

    public static func copy(_ source: URL, to directory: URL, name proposed: String? = nil) throws -> Attachment {
        let name = (proposed ?? source.lastPathComponent).precomposedStringWithCanonicalMapping
        let info = try source.resourceValues(forKeys:[.isRegularFileKey,.isSymbolicLinkKey,.fileSizeKey])
        guard !name.isEmpty,!name.hasPrefix("."),name.utf8.count <= 255,
              !name.contains(where: { $0 == "/" || $0 == "\\" || $0.unicodeScalars.contains(where: CharacterSet.controlCharacters.contains) }),
              info.isRegularFile == true,info.isSymbolicLink != true,let size = info.fileSize,size <= 64*1024*1024
        else { throw CocoaError(.fileReadUnsupportedScheme) }
        let attachment = Attachment(id:UUID().uuidString.lowercased(),name:name)
        let folder = directory.appendingPathComponent(attachment.id,isDirectory:true)
        try FileManager.default.createDirectory(at:folder,withIntermediateDirectories:true)
        let target = folder.appendingPathComponent(name)
        try FileManager.default.copyItem(at:source,to:target)
        let handle = try FileHandle(forWritingTo:target)
        defer { try? handle.close() }
        try handle.synchronize()
        return attachment
    }

    public func publish(staging: URL, into root: URL) throws {
        guard text.utf8.count <= 32768,files.count <= 16,
              !text.trimmingCharacters(in:.whitespacesAndNewlines).isEmpty || !files.isEmpty
        else { throw CocoaError(.fileWriteUnknown) }
        let manifest = staging.appendingPathComponent("share.json")
        try JSONEncoder().encode(self).write(to:manifest,options:.atomic)
        let handle = try FileHandle(forWritingTo:manifest)
        defer { try? handle.close() }
        try handle.synchronize()
        try FileManager.default.moveItem(at:staging,to:root.appendingPathComponent(id,isDirectory:true))
    }

    public static func read(from folder: URL) throws -> InboxShare {
        let url = folder.appendingPathComponent("share.json")
        let info = try url.resourceValues(forKeys:[.isRegularFileKey,.isSymbolicLinkKey,.fileSizeKey])
        guard info.isRegularFile == true,info.isSymbolicLink != true,(info.fileSize ?? Int.max) <= 64*1024
        else { throw CocoaError(.fileReadCorruptFile) }
        let share = try JSONDecoder().decode(Self.self,from:Data(contentsOf:url))
        guard UUID(uuidString:share.id) != nil,share.id == folder.lastPathComponent,share.files.count <= 16,share.text.utf8.count <= 32768
        else { throw CocoaError(.fileReadCorruptFile) }
        return share
    }
}
