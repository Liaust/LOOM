import Foundation
import CryptoKit

/// Private, data-only appearance imports; not a note or download working set.
public final class AppearanceStore {
    private let base: URL
    private let files = FileManager.default
    public init(base: URL) { self.base = base.appendingPathComponent("appearance", isDirectory: true) }
    private func fail() -> WorkspaceFailure { .invalid("The appearance pack is invalid or unsafe. The previous theme is preserved.") }
    private func matches(_ value: String,_ pattern: String) -> Bool { value.range(of: pattern, options: .regularExpression) != nil }

    public func status(bundledPack: URL? = nil) throws -> [String:Any] {
        let pointer = base.appendingPathComponent("current.json")
        guard files.fileExists(atPath:pointer.path) else {
            // Only initial installation returns the preset. Later opens respect the saved phone theme.
            if let bundledPack { return try importFile(bundledPack) }
            return ["pack":NSNull()]
        }
        let info = try JSONSerialization.jsonObject(with:Data(contentsOf:pointer)) as? [String:Any]
        guard let id = info?["id"] as? String, UUID(uuidString:id) != nil else { throw fail() }
        let directory = base.appendingPathComponent(id,isDirectory:true)
        let pack = try JSONSerialization.jsonObject(with:Data(contentsOf:directory.appendingPathComponent("pack.json")))
        return ["pack":pack,"asset_base_url":directory.absoluteString]
    }

    public func importFile(_ source: URL) throws -> [String:Any] {
        let info = try source.resourceValues(forKeys:[.isRegularFileKey,.isSymbolicLinkKey,.fileSizeKey])
        guard info.isRegularFile == true, info.isSymbolicLink != true, (info.fileSize ?? Int.max) <= 48*1024*1024 else { throw fail() }
        let bytes = try Data(contentsOf:source)
        guard let input = try JSONSerialization.jsonObject(with:bytes) as? [String:Any], input["schema"] as? Int == 1,
              input["kind"] as? String == "loom-private-appearance", let pack = input["pack"] as? [String:Any],
              pack["schema"] as? Int == 1, let sourceID = pack["id"] as? String, UUID(uuidString:sourceID) != nil,
              let version = pack["version"] as? String, version.count <= 80,
              let variants = pack["variants"] as? [[String:Any]], !variants.isEmpty, variants.count <= 40,
              let maps = pack["files"] as? [String:Any], maps.count <= 20,
              let products = pack["products"] as? [String:Any], products.count <= 4,
              let names = pack["assets"] as? [String], names.count <= 3000, Set(names).count == names.count,
              let encoded = input["assets"] as? [String:String], Set(names) == Set(encoded.keys) else { throw fail() }
        let allowed = Set(names), prefix = "loom-theme://pack/\(sourceID)/"
        var nodes = 0
        func validate(_ value: Any,_ depth: Int = 0) throws {
            nodes += 1
            guard depth <= 12, nodes <= 300000 else { throw fail() }
            if let text = value as? String {
                guard text.utf8.count <= 16000 else { throw fail() }
                if text.hasPrefix("loom-theme:") {
                    guard text.hasPrefix(prefix), allowed.contains(String(text.dropFirst(prefix.count))) else { throw fail() }
                } else if matches(text,"(?i)(?:[a-z][a-z0-9+.-]*://|javascript:|data:|file:)") { throw fail() }
            } else if let object = value as? [String:Any] {
                for (key,item) in object { guard key.utf8.count <= 500 else { throw fail() }; try validate(item,depth+1) }
            } else if let array = value as? [Any] { for item in array { try validate(item,depth+1) } }
        }
        try validate(pack)
        for variant in variants {
            guard let family = variant["family"] as? String, matches(family,"^[A-Za-z]{2,20}$"),
                  variant["highContrast"] is Bool, let colors = variant["colors"] as? [String:String], colors.count <= 2000,
                  let tokens = variant["tokens"] as? [[String:Any]], tokens.count <= 500 else { throw fail() }
            for (key,color) in colors { guard key.count <= 150, matches(color,"^#[a-fA-F0-9]{3,8}$") else { throw fail() } }
            for token in tokens {
                guard token["scope"] is String || token["scope"] is [String], let settings = token["settings"] as? [String:String] else { throw fail() }
                guard settings.keys.allSatisfy({ ["foreground","background","fontStyle"].contains($0) }) else { throw fail() }
            }
        }
        for map in maps.values {
            guard let value = map as? [String:Any], let definitions = value["definitions"] as? [String:[String:String]], definitions.count <= 3000 else { throw fail() }
            for definition in definitions.values {
                guard let filled = definition["filled"], let outlined = definition["outlined"], filled.hasPrefix(prefix), outlined.hasPrefix(prefix), filled.hasSuffix(".svg"), outlined.hasSuffix(".svg") else { throw fail() }
            }
        }
        for product in products.values {
            guard let value = product as? [String:Any], let fonts = value["fonts"] as? [String:String], fonts.count <= 8,
                  let definitions = value["definitions"] as? [String:[String:String]], definitions.count <= 2000 else { throw fail() }
            guard fonts.values.allSatisfy({ $0.hasPrefix(prefix) && $0.hasSuffix(".woff2") }) else { throw fail() }
            for definition in definitions.values {
                guard let font = definition["font"], fonts[font] != nil, let character = definition["character"], character.unicodeScalars.count == 1 else { throw fail() }
            }
        }
        let id = UUID().uuidString.lowercased(), stage = base.appendingPathComponent(".import-\(id)",isDirectory:true)
        try files.createDirectory(at:stage,withIntermediateDirectories:true)
        defer { try? files.removeItem(at:stage) }
        var total = 0
        for name in names {
            guard matches(name,"^[a-f0-9]{64}\\.(svg|woff2)$"), let data = Data(base64Encoded:encoded[name]!), data.count <= 2*1024*1024 else { throw fail() }
            total += data.count; guard total <= 32*1024*1024 else { throw fail() }
            guard SHA256.hash(data:data).map({String(format:"%02x",$0)}).joined() == String(name.prefix(64)) else { throw fail() }
            if name.hasSuffix(".woff2") { guard data.prefix(4) == Data("wOF2".utf8) else { throw fail() } }
            else {
                guard let svg = String(data:data,encoding:.utf8), matches(svg,"(?is)^\\s*(?:<\\?xml[^>]*>\\s*)?<svg[\\s>]"),
                      !matches(svg,"(?is)<(?:script|foreignObject)\\b|<!DOCTYPE|<!ENTITY|\\bon\\w+\\s*=|@import|(?:href|src)\\s*=\\s*(?![\"']#[A-Za-z0-9_.:-]+[\"'])|url\\s*\\(\\s*(?![\"']?#[A-Za-z0-9_.:-]+[\"']?\\s*\\))") else { throw fail() }
            }
            try data.write(to:stage.appendingPathComponent(name),options:.atomic)
        }
        let packData = try JSONSerialization.data(withJSONObject:pack,options:[.sortedKeys,.withoutEscapingSlashes])
        guard packData.count <= 4*1024*1024, let text = String(data:packData,encoding:.utf8) else { throw fail() }
        // A new local identity prevents replacement of files used by open views.
        let local = text.replacingOccurrences(of:prefix,with:"loom-theme://pack/\(id)/")
        var localPack = try JSONSerialization.jsonObject(with:Data(local.utf8)) as! [String:Any]
        localPack["id"] = id
        try JSONSerialization.data(withJSONObject:localPack).write(to:stage.appendingPathComponent("pack.json"),options:.atomic)
        try files.moveItem(at:stage,to:base.appendingPathComponent(id,isDirectory:true))
        try JSONSerialization.data(withJSONObject:["id":id]).write(to:base.appendingPathComponent("current.json"),options:.atomic)
        var result = try status()
        if let preferences = input["preferences"] as? [String:Any] { result["preferences"] = preferences }
        return result
    }
}
