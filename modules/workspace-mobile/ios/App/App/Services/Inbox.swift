import Foundation
import ImageIO

extension MainWorkspace {
    private static let inboxDirectory = "Documents/Inbox"

    private func blankInbox(root: String = "", box: String = "") -> [String:Any] {
        ["root":root,"box_id":box,"content":"","task":false,"taskTitle":"","attachments":[[String:Any]]()]
    }

    private func publicInbox(_ draft: [String:Any]) -> [String:Any] {
        var result = draft
        result["attachments"] = (draft["attachments"] as? [[String:String]] ?? []).map {
            ["id":$0["id"] ?? "","name":$0["name"] ?? ""]
        }
        return result
    }

    func stageInbox(_ files: [URL], taskSheet: Bool) throws -> [String:Any] {
        let store = try journal()
        let key = taskSheet ? "draft:task" : "draft"
        var draft = try store.inboxRecord(key) ?? blankInbox()
        var attachments = draft["attachments"] as? [[String:String]] ?? []
        guard attachments.count + files.count <= 16 else { throw WorkspaceFailure.invalid("Attach up to sixteen files to one message.") }
        for file in files {
            let name = file.lastPathComponent.precomposedStringWithCanonicalMapping
            guard RemoteStore.validPath(name), !name.hasPrefix("."),
                  file.standardizedFileURL.path.hasPrefix(base.standardizedFileURL.appendingPathComponent("uploads").path+"/")
            else { throw WorkspaceFailure.invalid("Choose a visible, staged attachment.") }
            attachments.append(["id":UUID().uuidString.lowercased(),"name":name,"staging":file.path])
        }
        draft["attachments"] = attachments
        try store.saveInbox(key,draft)
        return publicInbox(draft)
    }

    private func importSharedInbox(into store: RemoteStore) throws {
        guard let root = InboxShare.location(),FileManager.default.fileExists(atPath:root.path) else { return }
        let folders = try FileManager.default.contentsOfDirectory(at:root,includingPropertiesForKeys:[.isDirectoryKey,.isSymbolicLinkKey],options:.skipsHiddenFiles)
        for folder in folders.sorted(by:{ $0.lastPathComponent < $1.lastPathComponent }) {
            let info = try folder.resourceValues(forKeys:[.isDirectoryKey,.isSymbolicLinkKey])
            guard info.isDirectory == true,info.isSymbolicLink != true,let share = try? InboxShare.read(from:folder) else { continue }
            if try store.inboxRecord("share:"+share.id) != nil {
                try? FileManager.default.removeItem(at:folder)
                continue
            }
            var draft = try store.inboxRecord("draft") ?? blankInbox()
            var attachments = draft["attachments"] as? [[String:String]] ?? []
            let original = draft["content"] as? String ?? ""
            let text = [original,share.text].filter { !$0.isEmpty }.joined(separator:"\n")
            guard text.utf8.count <= 32768,attachments.count+share.files.count <= 16 else { break }
            let staging = base.appendingPathComponent("uploads",isDirectory:true)
            for item in share.files {
                guard UUID(uuidString:item.id) != nil,RemoteStore.validPath(item.name),!item.name.contains("/") else {
                    throw WorkspaceFailure.invalid("A staged share has an invalid attachment.")
                }
                let source = folder.appendingPathComponent(item.id,isDirectory:true).appendingPathComponent(item.name)
                let file = try InboxShare.copy(source,to:staging,name:item.name)
                let target = staging.appendingPathComponent(file.id,isDirectory:true).appendingPathComponent(file.name)
                attachments.append(["id":file.id,"name":file.name,"staging":target.path])
            }
            draft["content"] = text
            draft["attachments"] = attachments
            try store.acceptInboxShare(share.id,draft:draft)
            try? FileManager.default.removeItem(at:folder)
        }
    }

    func inboxStat(root: String,path: String,revision: String) async throws -> [String:Any] {
        let entry = try await object("stat",query:["root":root,"path":path],enhancedRevision:true)
        guard entry["revision"] as? String == revision
        else { throw WorkspaceFailure.invalid("This Inbox file has changed at its recorded path.") }
        return entry
    }

    func readInboxOriginal(root: String,path: String,revision: String) async throws -> [String:Any] {
        let original = try await asset(root:root,path:path,inboxRevision:revision)
        guard let entry = original["entry"] as? [String:Any],(entry["size"] as? NSNumber)?.intValue ?? Int.max <= 512*1024,
              let raw = original["url"] as? String,let url = URL(string:raw),
              let text = try? String(contentsOf:url,encoding:.utf8),!text.contains("\0")
        else { throw WorkspaceFailure.invalid("This Inbox file cannot be opened as a small UTF-8 note.") }
        return ["root":root,"path":path,"text":text,"writable":false,"revision":revision,"source_state":"read_only"]
    }

    private func inboxBinding(_ input: [String:Any], write: Bool = false) throws -> (root: String, box: String) {
        let root = input["root"] as? String ?? "", box = input["box_id"] as? String ?? ""
        guard !box.isEmpty, (root == "box" || root.hasPrefix("box:")), inboxRootDescriptors.contains(where: {
            let scope = $0["path"] as? String ?? ""
            return $0["ref"] as? String == root && $0["box_id"] as? String == box &&
              $0["available"] as? Bool != false && (!write || $0["writable"] as? Bool == true) &&
              (scope.isEmpty || scope == Self.inboxDirectory || Self.inboxDirectory.hasPrefix(scope+"/"))
        }) else { throw WorkspaceFailure.invalid("Choose the original Inbox Box. Its saved data remains on this device.") }
        return (root,box)
    }

    func inboxRequest(_ input: [String:Any]) async throws -> [String:Any] {
        let action = input["action"] as? String ?? ""
        let store = try journal()
        let taskSheet = input["taskSheet"] as? Bool == true
        let key = taskSheet ? "draft:task" : "draft"
        var draft = try store.inboxRecord(key) ?? blankInbox()
        switch action {
        case "draft":
            if taskSheet { return publicInbox(draft) }
            try importSharedInbox(into:store)
            return publicInbox(try store.inboxRecord("draft") ?? draft)
        case "staged":
            return publicInbox(draft)
        case "thumbnail":
            let files = draft["attachments"] as? [[String:String]] ?? []
            guard let id = input["id"] as? String,
                  let path = files.first(where: { $0["id"] == id })?["staging"] else { return [:] }
            let file = URL(fileURLWithPath:path).resolvingSymlinksInPath()
            let uploads = base.appendingPathComponent("uploads").resolvingSymlinksInPath()
            let options: [CFString:Any] = [kCGImageSourceCreateThumbnailFromImageAlways:true,
                                           kCGImageSourceCreateThumbnailWithTransform:true,
                                           kCGImageSourceThumbnailMaxPixelSize:128]
            let jpeg = NSMutableData()
            guard file.path.hasPrefix(uploads.path+"/"),
                  let source = CGImageSourceCreateWithURL(file as CFURL,nil),
                  let image = CGImageSourceCreateThumbnailAtIndex(source,0,options as CFDictionary),
                  let destination = CGImageDestinationCreateWithData(jpeg,"public.jpeg" as CFString,1,nil)
            else { return [:] }
            CGImageDestinationAddImage(destination,image,nil)
            guard CGImageDestinationFinalize(destination) else { return [:] }
            return ["src":"data:image/jpeg;base64,"+jpeg.base64EncodedString()]
        case "save","send":
            let content = input["content"] as? String ?? "", title = input["taskTitle"] as? String ?? ""
            guard content.utf8.count <= 32768,title.utf8.count <= 240 else { throw WorkspaceFailure.invalid("Inbox supports up to 32 KiB of text and a 240-byte task title.") }
            draft["content"] = content
            draft["position"] = input["position"] as? [String:Any]
            draft["taskTitle"] = title
            draft["task"] = input["task"] as? Bool ?? false
            let detached = Set(input["detached"] as? [String] ?? [])
            draft["detached"] = Array(detached)
            if let root = input["root"] as? String,!root.isEmpty,let box = input["box_id"] as? String,!box.isEmpty {
                draft["root"] = root
                draft["box_id"] = box
            }
            try store.saveInbox(key,draft)
            if action == "save" { return publicInbox(draft) }
            let binding = try inboxBinding(draft,write:true)
            let task = draft["task"] as? Bool ?? false
            let files = draft["attachments"] as? [[String:String]] ?? []
            draft["attachments"] = files.filter { !detached.contains($0["id"] ?? "") }
            let rendered = input["renderedContent"] as? String ?? content
            guard rendered.utf8.count <= 32768 else { throw WorkspaceFailure.invalid("Shorten the message before saving.") }
            draft["content"] = rendered
            draft["shareTaskBody"] = task && input["shareTaskBody"] as? Bool == true
            let hasText = !rendered.trimmingCharacters(in:.whitespacesAndNewlines).isEmpty
            let hasTitle = !title.trimmingCharacters(in:.whitespacesAndNewlines).isEmpty
            guard (!task || hasTitle),hasText || task || !(draft["attachments"] as? [[String:String]] ?? []).isEmpty
            else { throw WorkspaceFailure.invalid("Add a message, attachment or shared task title.") }
            let id = UUID().uuidString.lowercased()
            draft["id"] = id
            let timestamp = ISO8601DateFormatter()
            timestamp.formatOptions = [.withInternetDateTime,.withFractionalSeconds]
            draft["sent_at"] = timestamp.string(from:Date())
            let empty = blankInbox(root:binding.root,box:binding.box)
            try store.queueInbox(id,draft,draft:empty,taskSheet:taskSheet)
            for file in files where detached.contains(file["id"] ?? "") {
                if let path = file["staging"] { try? FileManager.default.removeItem(atPath:path) }
            }
            Task { await self.syncInbox() }
            return publicInbox(empty)
        case "remove":
            let id = input["id"] as? String ?? ""
            let attachments = draft["attachments"] as? [[String:String]] ?? []
            draft["attachments"] = attachments.filter { $0["id"] != id }
            try store.saveInbox(key,draft)
            if let source = attachments.first(where: { $0["id"] == id })?["staging"] {
                try? FileManager.default.removeItem(atPath:source)
            }
            return publicInbox(draft)
        case "pending":
            return ["items":try store.pendingInbox().map {
                ["id":$0["id"] ?? "","root":$0["root"] ?? "","box_id":$0["box_id"] ?? "","error":$0["error"] ?? ""]
            }]
        case "retry":
            await syncInbox(retry:true)
            return [:]
        case "list","show":
            let binding = try inboxBinding(input)
            var query = ["root":binding.root,"box_id":binding.box]
            let route: String
            if action == "show" {
                guard let id = input["id"] as? String,UUID(uuidString:id) != nil else { throw WorkspaceFailure.invalid("Choose an exact Inbox message.") }
                route = "inbox/"+id
            } else {
                route = "inbox"
                query["q"] = input["q"] as? String
                query["cursor"] = input["cursor"] as? String
                query["unfiled"] = input["unfiled"] as? Bool == true ? "true" : "false"
            }
            let result = try await object(route,query:query)
            guard store.identity == connectionIdentity() else { throw WorkspaceFailure.invalid("The device pairing changed. Reopen Inbox.") }
            return result
        default:
            throw WorkspaceFailure.invalid("Unsupported Inbox action.")
        }
    }

    func syncInbox(retry: Bool = false) async {
        guard inboxCanSend,!sendingInbox,let store = try? journal() else { return }
        sendingInbox = true
        defer { sendingInbox = false; notifyInboxChanged() }
        guard let records = try? store.pendingInbox() else { return }
        for record in records {
            guard inboxCanSend,store.identity == connectionIdentity(),let id = record["id"] as? String else { return }
            if record["held"] as? Bool == true && !retry { continue }
            do {
                try await ensureSession()
                let binding = try inboxBinding(record,write:true)
                let attachments = record["attachments"] as? [[String:String]] ?? []
                let folder = Self.inboxDirectory+"/"+id
                var uploadIDs: [String] = []
                for item in attachments {
                    guard let key = item["id"],let name = item["name"],let staging = item["staging"],
                          let prefix = inboxOperationPrefix,store.identity == connectionIdentity()
                    else { throw WorkspaceFailure.invalid("The staged Inbox attachment is unavailable in this pairing.") }
                    let uploadID = prefix.replacingOccurrences(of:"desktop_",with:"desktop_upload_",options:.anchored)+key
                    if try store.operation(key) == nil {
                        let scopes = inboxRootDescriptors.filter { $0["ref"] as? String == binding.root && $0["writable"] as? Bool == true }
                            .compactMap { $0["path"] as? String }
                        for path in ["Documents",Self.inboxDirectory,folder] where scopes.contains(where: {
                            $0.isEmpty || path == $0 || path.hasPrefix($0+"/")
                        }) {
                            do {
                                let item = try await object("stat",query:["root":binding.root,"path":path])
                                guard item["kind"] as? String == "directory" else { throw WorkspaceFailure.invalid("The Inbox folder is occupied by a file.") }
                            } catch let failure as MainConnectionFailure where failure.status == 404 {
                                let made = try await create(root:binding.root,path:path,directory:true,text:"",id:UUID().uuidString)
                                if made["pending"] as? Bool == true { throw WorkspaceFailure.invalid("The Inbox folder is awaiting Main.") }
                            }
                            guard store.identity == connectionIdentity() else { throw WorkspaceFailure.invalid("The device pairing changed. Original attachments remain saved.") }
                        }
                        try queueStagedUpload(URL(fileURLWithPath:staging),root:binding.root,path:folder+"/"+name,id:key,box:binding.box)
                    } else if try store.operation(key)?["state"] == "held",retry {
                        try store.state(key,"queued")
                    }
                    uploadIDs.append(uploadID)
                }
                if !attachments.isEmpty { await syncUploads() }
                for item in attachments {
                    guard let key = item["id"],let saved = try store.operation(key),saved["state"] == "accepted" else {
                        throw WorkspaceFailure.invalid("An Inbox attachment is awaiting Main. Its bytes remain saved.")
                    }
                }
                guard store.identity == connectionIdentity() else { throw WorkspaceFailure.invalid("The device pairing changed. Reopen Inbox.") }
                var payload: [String:Any] = ["id":id,"root":binding.root,"box_id":binding.box,"content":record["content"] ?? "","uploads":uploadIDs]
                if record["task"] as? Bool == true { payload["task_title"] = record["taskTitle"] }
                if record["shareTaskBody"] as? Bool == true { payload["share_task_body"] = true }
                payload["sent_at"] = record["sent_at"]
                let accepted = try await object("inbox",method:"POST",body:payload)
                guard store.identity == connectionIdentity(),accepted["id"] as? String == id,accepted["box_id"] as? String == binding.box
                else { throw WorkspaceFailure.invalid("Main returned an unrelated Inbox receipt.") }
                try store.finishInbox(id)
                for item in attachments {
                    if let file = item["staging"] { try? FileManager.default.removeItem(atPath:file) }
                }
            } catch {
                var pending = record
                pending["error"] = error.localizedDescription
                if let status = (error as? MainConnectionFailure)?.status { pending["held"] = [400,403,409].contains(status) }
                try? store.saveInbox(id,pending)
            }
        }
    }
}
