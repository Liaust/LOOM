import Foundation
import CryptoKit

private struct PathReviewFailure: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}

actor MainWorkspace {
    let base: URL
    private let cache: URL
    private let connection = MainConnection()
    private let event: ([String:Any]) -> Void
    private var store: RemoteStore?
    private var session: [String:Any] = [:]
    private var rootsCache: [[String:Any]] = []
    private var draining = false
    private var sendingTasks = false
    private var pairing = false
    private var uploading = false
    private var uploadRetryAt = Date.distantPast
    var sendingInbox = false
    private var suspended = false
    private var active = true
    private var offline = UserDefaults.standard.bool(forKey:"loom.main.work-offline")
    private var lastError = ""
    private var watches: [String:(id: UUID, task: Task<Void,Never>)] = [:]
    private var watchReplays = Set<UUID>()
    private var watchStreams: [String:UUID] = [:]
    private var watchObservations: [String:[String:String]] = [:]
    private var watched: [String:[String]] = [:]
    private var directoryReads: [String:[String:UUID]] = [:]
    private var moving: [(root: String,path: String)] = []
    private var displayedAssets = Set<URL>()
    private var candidates: [String:(root: String,path: String,store: RemoteStore,base: String?,note: [String:Any])] = [:]

    var inboxCanSend: Bool { active && !offline && !suspended && !pairing }
    var inboxOperationPrefix: String? { session["operation_prefix"] as? String }
    var inboxRootDescriptors: [[String:Any]] { rootsCache }
    func notifyInboxChanged() { event(["type":"inbox"]) }

    private func pathIsMoving(_ root: String,_ path: String) -> Bool { moving.contains { $0.root == root && (path == $0.path || path.hasPrefix($0.path+"/")) } }

    init(base: URL, event: @escaping ([String:Any]) -> Void) {
        self.base = base
        self.cache = FileManager.default.urls(for:.cachesDirectory,in:.userDomainMask)[0].appendingPathComponent("LoomMain")
        self.event = event
        rootsCache = UserDefaults.standard.array(forKey:"loom.main.roots") as? [[String:Any]] ?? []
    }

    func journal() throws -> RemoteStore {
        if let store { return store }
        guard let identity = connectionIdentity() else { throw WorkspaceFailure.invalid("Connect this device to Main first. Local drafts remain available.") }
        let value = try RemoteStore(base:base,identity:identity)
        store = value
        lastError = ""
        return value
    }

    func connectionIdentity() -> String? {
        let info = connection.info()
        guard let id = info["client_id"] as? String,!id.isEmpty,let endpoint = info["endpoint"] as? String else { return nil }
        return endpoint + "/" + id
    }
    func requireNetwork() throws {
        if offline || suspended { throw WorkspaceFailure.invalid("Working offline. Saved changes remain queued on this device.") }
    }
    func object(_ route: String, method: String = "GET", query: [String:String] = [:], body: [String:Any]? = nil, enhancedRevision: Bool = false) async throws -> [String:Any] {
        try requireNetwork()
        guard let value = try await connection.json(route,method:method,query:query,body:body,enhancedRevision:enhancedRevision) as? [String:Any] else { throw WorkspaceFailure.invalid("Main returned unexpected metadata.") }
        return value
    }
    func ensureSession() async throws {
        if session["operation_prefix"] != nil { return }
        session = try await object("session")
        event(["type":"connection","state":"connected"])
    }
    private func writable(_ root: String) -> Bool {
        guard let item = rootsCache.first(where: { $0["ref"] as? String == root }) else { return false }
        return item["writable"] as? Bool == true && item["read_only"] as? Bool != true && item["available"] as? Bool != false
    }
    private func allowWrite(_ root: String) throws { guard writable(root) else { throw WorkspaceFailure.invalid("This root is read-only on this device.") } }
    private func stablePath(_ root: String,_ path: String,excluding: Set<String> = []) throws {
        guard !pathIsMoving(root,path),try !journal().pathMutation(root:root,path:path,excluding:excluding) else { throw WorkspaceFailure.invalid("A saved Main path change is pending. The current draft is preserved; wait for its receipt before editing this path.") }
    }
    private func normalized(_ item: [String:Any], root: String) -> [String:Any] {
        var value = item
        value["root"] = root
        value["path"] = item["relative_path"] ?? item["path"]
        value["writable"] = writable(root) && item["read_only"] as? Bool != true
        value["availability"] = "remote"
        if let path = value["path"] as? String,let store,let file = try? store.fileURL(root:root,path:path),FileManager.default.fileExists(atPath:file.path) { value["availability"] = "local" }
        return value
    }

    func roots(refresh: Bool = false) async throws -> [[String:Any]] {
        guard connection.info()["connectedConfigured"] as? Bool == true else { return [] }
        if !refresh && !rootsCache.isEmpty {
            if active && !offline { Task { try? await self.refreshRoots() } }
            return rootsCache
        }
        return try await refreshRoots()
    }
    @discardableResult private func refreshRoots() async throws -> [[String:Any]] {
        try requireNetwork()
        let identity = connectionIdentity()
        try await ensureSession()
        guard let values = try await connection.json("roots") as? [[String:Any]], identity == connectionIdentity() else {
            throw WorkspaceFailure.invalid("Main returned an invalid root inventory.")
        }
        let changed = !NSArray(array: rootsCache).isEqual(to: values)
        rootsCache = values
        UserDefaults.standard.set(values,forKey:"loom.main.roots")
        if changed { event(["type":"roots"]) }
        return values
    }

    func pairFile(_ file: URL) async throws -> [String:Any] {
        guard !sendingInbox else { throw WorkspaceFailure.invalid("Finish the current Inbox send before reconnecting.") }
        guard !sendingTasks, !pairing else { throw WorkspaceFailure.invalid("Finish the current task sync before reconnecting.") }
        if connectionIdentity() != nil, !(try journal().workPending()).isEmpty { throw WorkspaceFailure.invalid("Resolve pending task changes before replacing this connection.") }
        pairing = true
        defer { pairing = false }
        if connection.info()["connectedConfigured"] as? Bool == true,!(try journal().allPending()).isEmpty { throw WorkspaceFailure.invalid("Resolve or export pending Main edits before replacing this device connection.") }
        let bytes = try Data(contentsOf:file)
        guard bytes.count <= 128 * 1024,let input = try JSONSerialization.jsonObject(with:bytes) as? [String:Any],let endpoint = input["endpoint"] as? String,let code = input["code"] as? String else { throw WorkspaceFailure.invalid("Choose the operator-issued Loom connection file, not a note or credential export.") }
        let certificate = (input["certificate_der"] as? String).flatMap { Data(base64Encoded:$0) }
        if input["certificate_der"] != nil && certificate == nil { throw WorkspaceFailure.invalid("The connection certificate is invalid.") }
        let client = try await connection.pair(endpoint:endpoint,code:code,certificateDER:certificate)
        stopWatches(); watchObservations.removeAll()
        store = nil; session = [:]; rootsCache = []; lastError = ""; offline = false
        UserDefaults.standard.set(false,forKey:"loom.main.work-offline")
        UserDefaults.standard.removeObject(forKey:"loom.main.roots")
        _ = try journal()
        // The single-use invitation has already succeeded. A network drop on
        // the next request must not prompt a second enrollment.
        do { _ = try await refreshRoots() } catch { networkError(error) }
        return client
    }

    func status() throws -> [String:Any] {
        var result = connection.info()
        result["offline"] = offline
        result["last_error"] = lastError
        result["connection"] = offline ? "offline" : !lastError.isEmpty ? "unavailable" : session.isEmpty ? "not_verified" : "connected"
        result["task_pending"] = (try? journal().workPending().count) ?? 0
        result["pending"] = (try? journal().allPending())?.map { row in
            let retry = ["queued","sending","pending"].contains(row["state"] ?? "") ||
                row["state"] == "held" && (row["kind"] == "upload" ||
                    row["request"] == "" && ["create","mkdir"].contains(row["kind"] ?? ""))
            return ["id":row["id"] ?? "","root":row["root"] ?? "","path":row["path"] ?? "",
                    "target":row["target"] ?? "","kind":row["kind"] ?? "","directory":row["directory"] ?? "0",
                    "state":row["state"] ?? "","error":row["error"] ?? "","can_retry":retry ? "1" : "0"]
        } ?? []
        result["refused_edits"] = (try? journal().refusedEditHistory()) ?? []
        return result
    }

    func lifecycle(_ foreground: Bool) {
        active = foreground
        if !foreground { stopWatches() }
        else if !offline {
            if connectionIdentity() != nil { Task { try? await self.refreshRoots() } }
            startSync()
            for (root,paths) in watched { startWatch(root,paths:paths) }
        }
    }
    func setOffline(_ value: Bool) async throws -> [String:Any] {
        offline = value; UserDefaults.standard.set(value,forKey:"loom.main.work-offline")
        stopWatches()
        if !value {
            defer { for (root,paths) in watched { startWatch(root,paths:paths) } }
            session = [:]
            do { _ = try await refreshRoots() }
            catch { networkError(error); throw error }
            lastError = ""; startSync()
            event(["type":"connection","state":"connected"])
        } else { event(["type":"connection","state":"offline"]) }
        return try status()
    }

    private func stopWatches() {
        for watch in watches.values { watch.task.cancel() }
        watches.removeAll(); watchStreams.removeAll()
    }

    func watch(root: String,paths: [String]) throws {
        let safe = Array(Set(paths.filter { RemoteStore.validPath($0,empty:true) })).sorted()
        guard safe.count <= 16 else { throw WorkspaceFailure.invalid("Expand fewer directories for this mobile view.") }
        if watched[root] == safe { return }
        watched[root] = safe
        watches.removeValue(forKey:root)?.task.cancel()
        watchStreams.removeValue(forKey:root)
        if safe.isEmpty { watchObservations.removeValue(forKey:root) }
        if !safe.isEmpty && active && !offline { startWatch(root,paths:safe) }
    }
    private func startWatch(_ root: String,paths: [String]) {
        guard watches[root] == nil,active,!offline,!suspended,!paths.isEmpty,let identity = connectionIdentity() else { return }
        let id = UUID()
        let task = Task { [weak self] in
            guard let self else { return }
            await self.runWatch(root,paths:paths,id:id,identity:identity)
        }
        watches[root] = (id,task)
    }

    private func runWatch(_ root: String,paths: [String],id: UUID,identity: String) async {
        var failures = 0
        var interrupted = true
        defer { if watches[root]?.id == id {
            watches.removeValue(forKey:root); watchStreams.removeValue(forKey:root)
        } }
        while !Task.isCancelled, connectionIdentity() == identity {
            let reconcileReady = interrupted
            let stream = UUID()
            watchStreams[root] = stream
            let renewalThreshold = DispatchTime.now() + .seconds(40)
            do {
                try await connection.watch(root:root,paths:paths) { value in
                    Task { await self.changed(root,id:id,stream:stream,identity:identity,value:value,reconcile:reconcileReady) }
                }
                // Main's 45-second lease renews without refreshing every open
                // directory. An early EOF can also mean the watch lost its inode.
                interrupted = DispatchTime.now() < renewalThreshold
                failures = interrupted ? min(failures+1,5) : 0
            } catch {
                if Task.isCancelled { return }
                networkError(error)
                if let failure = error as? MainConnectionFailure,[400,401,403,404].contains(failure.status ?? 0) { return }
                interrupted = true
                failures = min(failures+1,5)
            }
            do { try await Task.sleep(nanoseconds:UInt64(failures == 0 ? 500 : min(30000,1000 << failures))*1_000_000) } catch { return }
        }
    }

    private func watching(_ root: String, id: UUID, identity: String) -> Bool {
        active && !offline && !suspended && watches[root]?.id == id && connectionIdentity() == identity
    }

    private func changed(_ root: String,id: UUID,stream: UUID,identity: String,value: [String:Any],reconcile: Bool) async {
        guard watching(root,id:id,identity:identity), watchStreams[root] == stream else { return }
        let paths = (value["paths"] as? [String] ?? []).map { $0 == "." ? "" : $0 }
        guard let kind = value["type"] as? String, ["ready","changed"].contains(kind),
              (value["root"] as? String ?? root) == root,
              Set(paths).isSubset(of: Set(watched[root] ?? [])) else { return }
        let ready = kind == "ready"
        if ready {
            lastError = ""
            if value.keys.contains("observations") {
                if !draining { Task { await self.sync() } }
                if !sendingInbox { Task { await self.syncInbox() } }
                do {
                    try acceptWatchObservations(root, paths:paths, observations:value["observations"] as? [String:String])
                } catch {
                    watchObservations.removeValue(forKey:root)
                    invalidateWatch(root,paths:watched[root] ?? [])
                }
                return
            }
            startSync()
            watchObservations.removeValue(forKey:root)
            guard watchReplays.insert(id).inserted else { return }
            defer { watchReplays.remove(id) }
            let covered = await replayWatch(root,paths:paths,id:id,stream:stream,identity:identity)
            guard watching(root,id:id,identity:identity), watchStreams[root] == stream, reconcile else { return }
            invalidateWatch(root, paths: paths.filter { !covered.contains($0) })
        } else {
            for path in paths { watchObservations[root]?.removeValue(forKey:path) }
            invalidateWatch(root, paths: paths)
        }
    }

    private func acceptWatchObservations(_ root: String, paths: [String], observations: [String:String]?) throws {
        guard let observations else { throw WorkspaceFailure.invalid("Main returned an invalid shallow directory observation.") }
        let repair = try shallowWatchRepair(watched:watched[root] ?? [],reported:paths,observations:observations,prior:watchObservations[root] ?? [:])
        if invalidateWatch(root,paths:repair) {
            watchObservations[root] = observations
        } else {
            watchObservations.removeValue(forKey:root)
        }
    }

    @discardableResult private func invalidateWatch(_ root: String, paths: [String], alreadyMarked: Bool = false) -> Bool {
        guard !paths.isEmpty else { return true }
        let marked = alreadyMarked || (try? journal().markWatchPages(root: root, folders: paths)) != nil
        for path in paths { directoryReads[root]?.removeValue(forKey: path) }
        event(["type":"directory","root":root,"paths":paths])
        return marked
    }

    private func replayWatch(_ root: String, paths: [String], id: UUID, stream: UUID, identity: String) async -> Set<String> {
        var covered = Set<String>()
        do {
            let store = try journal()
            let catalogue = try await connection.json("watch",query:["root":root])
            guard watching(root,id:id,identity:identity), watchStreams[root] == stream, self.store === store else { return covered }
            let sources = try JSONDecoder().decode([FileWatchSource].self, from: JSONSerialization.data(withJSONObject: catalogue))
            guard sources.count <= 32 else { return covered }
            for source in sources where source.valid {
                let selected = paths.filter(source.contains)
                guard !selected.isEmpty else { continue }
                var cursor = try store.watchPosition(root:root,source:source) ?? "start"
                for _ in 0..<4 {
                    let value = try await object("watch",query:["root":root,"collection":source.collection,"cursor":cursor])
                    guard watching(root,id:id,identity:identity), watchStreams[root] == stream, self.store === store else { return covered }
                    let page = try JSONDecoder().decode(FileWatchPage.self, from: JSONSerialization.data(withJSONObject: value))
                    try page.validate(source:source,cursor:cursor)
                    if page.status == "pending" { break }
                    let repair = cursor == "start" || page.status == "reset" ? selected : []
                    try store.applyWatchPage(root:root,source:source,cursor:cursor,page:page,watched:selected,baseline:repair)
                    invalidateWatch(root,paths:page.affectedFolders(watched:selected) + repair,alreadyMarked:true)
                    if page.status == "ready" && !page.more { covered.formUnion(selected) }
                    if page.status == "reset", cursor != "start" {
                        cursor = "start"
                        continue
                    }
                    guard page.more, let next = page.nextCursor else { break }
                    cursor = next
                }
            }
        } catch {
            // Older servers continue to supply the bounded directory stream.
        }
        return covered
    }
    private func networkError(_ error: Error) {
        lastError = (error as? MainConnectionFailure)?.message ?? error.localizedDescription
        event(["type":"connection","state":"unavailable","message":lastError])
    }

    func list(root: String,path: String,cursor: String = "",refresh: Bool = false) async throws -> [String:Any] {
        guard RemoteStore.validPath(path,empty:true) else { throw WorkspaceFailure.invalid("Invalid folder path.") }
        let store = try journal()
        if !refresh,let page = try store.page(root:root,path:path,cursor:cursor), offline || page["stale"] as? Bool != true { return page }
        let read = UUID()
        directoryReads[root, default: [:]][path] = read
        defer {
            if directoryReads[root]?[path] == read {
                directoryReads[root]?.removeValue(forKey:path)
                if directoryReads[root]?.isEmpty == true { directoryReads.removeValue(forKey:root) }
            }
        }
        do {
            let page = try await object("entries",query:["root":root,"path":path,"cursor":cursor,"limit":"100"])
            guard self.store === store,directoryReads[root]?[path] == read else {
                throw WorkspaceFailure.invalid("A newer directory listing superseded this response.")
            }
            guard let entries = page["entries"] as? [[String:Any]] else {
                throw WorkspaceFailure.invalid("Main returned an invalid directory page.")
            }
            var result = page
            let normalizedEntries = entries.map { normalized($0,root:root) }
            for entry in normalizedEntries { if let path = entry["path"] as? String { try store.cacheEntry(root:root,path:path,value:entry) } }
            result["entries"] = normalizedEntries
            result["complete"] = !(page["has_more"] as? Bool ?? false)
            try store.cachePage(root:root,path:path,cursor:cursor,value:result)
            return result
        } catch {
            guard self.store === store else { throw error }
            if !cursor.isEmpty,directoryReads[root]?[path] == read,(error as? MainConnectionFailure)?.status == 409 {
                return ["restart":true]
            }
            if directoryReads[root]?[path] == read { networkError(error) }
            if var saved = try store.page(root:root,path:path,cursor:cursor) { saved["stale"] = true; return saved }
            throw error
        }
    }

    func stat(root: String,path: String) async throws -> [String:Any] {
        let store = try journal()
        do {
            let entry = try await object("stat",query:["root":root,"path":path])
            guard self.store === store else { throw WorkspaceFailure.invalid("The device connection changed during the file read.") }
            let result = normalized(entry,root:root)
            try store.cacheEntry(root:root,path:path,value:result)
            return result
        }
        catch {
            guard self.store === store else { throw error }
            if var value = try? store.read(root:root,path:path) {
                value["writable"] = writable(root) && (try? store.cachedEntry(root:root,path:path)?["read_only"] as? Bool) != true
                return value
            }
            if var cached = try store.cachedEntry(root:root,path:path) { cached["stale"] = true; return cached }
            throw error
        }
    }
    private func readOriginal(root: String,path: String,store: RemoteStore) async throws -> [String:Any] {
        let value = try await asset(root:root,path:path)
        guard self.store === store else { throw WorkspaceFailure.invalid("The device connection changed during the file read.") }
        guard let url = value["url"] as? String,let location = URL(string:url) else { throw WorkspaceFailure.invalid("This cached text is unavailable.") }
        let bytes = try Data(contentsOf:location)
        guard bytes.count <= 512 * 1024,let text = String(data:bytes,encoding:.utf8),!text.contains("\0") else { throw WorkspaceFailure.invalid("This original is not small UTF-8 text. Open its file viewer instead.") }
        var result = value["entry"] as? [String:Any] ?? [:]
        result["text"] = text; result["revision"] = RemoteStore.hash(bytes); result["writable"] = false; result["source_state"] = "read_only"; result["availability"] = "cached"
        return result
    }

    func read(root: String,path: String,refresh: Bool = false) async throws -> [String:Any] {
        let store = try journal()
        let cached = try store.cachedEntry(root:root,path:path)
        if !writable(root) || cached?["read_only"] as? Bool == true {
            if var draft = try? store.read(root:root,path:path), try !store.pending(root:root,path:path).isEmpty {
                draft["writable"] = false
                return draft
            }
            return try await readOriginal(root:root,path:path,store:store)
        }
        let local = try? store.read(root:root,path:path)
        if var saved = local {
            let locked = try pathIsMoving(root,path) || store.pathMutation(root:root,path:path)
            saved["writable"] = writable(root) && !locked
            if !refresh {
                saved["refresh_on_open"] = active && !offline && !locked
                return saved
            }
            if try locked || !store.pending(root:root,path:path).isEmpty { return saved }
        }
        let base = try store.snapshot(root:root,path:path).map { try RemoteStore.json($0) }
        let note: [String:Any]
        do {
            note = try await object("note",query:["root":root,"path":path])
        } catch let failure as MainConnectionFailure where root == "storage" && [400,403].contains(failure.status ?? 0) {
            // A tab or a link can open managed content without listing its folder first.
            guard self.store === store, try store.pending(root:root,path:path).isEmpty else { throw failure }
            return try await readOriginal(root:root,path:path,store:store)
        }
        guard self.store === store, writable(root),
              note["root"] as? String == root, note["path"] as? String == path else {
            throw WorkspaceFailure.invalid("Main returned a note outside this request.")
        }
        guard !pathIsMoving(root,path), try !store.pathMutation(root:root,path:path),
              try store.pending(root:root,path:path).isEmpty,
              try store.snapshot(root:root,path:path).map({ try RemoteStore.json($0) }) == base else {
            // A save, move or another read won while this request was in flight.
            return try store.read(root:root,path:path)
        }
        if refresh,let saved = local {
            let id = UUID().uuidString
            if candidates.count >= 32 { candidates.removeAll() }
            candidates[id] = (root,path,store,base,note)
            var result = saved; result["candidate_id"] = id; result["candidate_revision"] = saved["revision"]
            return result
        }
        _ = try store.refresh(note)
        guard note["exists"] as? Bool == true else { throw WorkspaceFailure.invalid("This note is not present on Main. Any saved local copy remains in recovery.") }
        var result = try store.read(root:root,path:path); result["writable"] = writable(root)
        return result
    }
    private func applyRefresh(root: String,path: String,id: String,revision: String) throws -> [String:Any] {
        guard let candidate = candidates.removeValue(forKey:id),candidate.root == root,candidate.path == path else { throw WorkspaceFailure.invalid("This refresh expired. No working note changed.") }
        let store = try journal()
        guard candidate.store === store,writable(root),!pathIsMoving(root,path),
              try !store.pathMutation(root:root,path:path),try store.pending(root:root,path:path).isEmpty,
              try store.read(root:root,path:path)["revision"] as? String == revision,
              try store.snapshot(root:root,path:path).map({ try RemoteStore.json($0) }) == candidate.base else {
            throw WorkspaceFailure.invalid("The note changed before refresh placement. Its current saved bytes remain unchanged.")
        }
        _ = try store.refresh(candidate.note)
        if candidate.note["exists"] as? Bool != true { return ["exists":false,"root":root,"path":path] }
        let locked = try store.pathMutation(root:root,path:path)
        var result = try store.read(root:root,path:path); result["writable"] = writable(root) && !locked; return result
    }

    func save(root: String,path: String,text: String,expected: String,id: String) throws -> [String:Any] {
        try allowWrite(root)
        try stablePath(root,path)
        let store = try journal()
        let operation = try store.enqueue(id:id,root:root,path:path,kind:"edit",text:text,expected:expected)
        var result = try store.read(root:root,path:path)
        result["operation_id"] = id
        guard (result["text"] as? String)?.utf8.elementsEqual(text.utf8) == true else { throw WorkspaceFailure.invalid("A newer working copy exists. The retained payload is safe, but this save cannot acknowledge another version.") }
        // Acknowledge actual materialized bytes, never fabricate a revision.
        if !RemoteStore.isSourceAccepted(operation["state"]) { startSync() }
        return result
    }
    private func pendingTasks(discard: String?) throws -> [String:Any] {
        let local = try journal()
        if let id = discard { try local.finishWork(id, held:true) }
        let items: [[String:String]] = try local.workPending().map { row in
            let body = try RemoteStore.object(row["body"] ?? "")
            return ["id":row["id"] ?? "", "task":row["task"] ?? "", "state":row["state"] ?? "",
                    "message":row["message"] ?? "", "status":body["status"] as? String ?? "",
                    "question":body["question_id"] as? String ?? "", "text":body["text"] as? String ?? ""]
        }
        return ["items":items]
    }

    private func taskChangeError(_ status: Int) -> String {
        switch status {
        case 401,403: return "This device doesn’t have access to tasks."
        case 404,405: return "Tasks or this record aren’t available on Main."
        case 409,412: return "The task or question changed. Review the current task before trying again."
        default: return "Main did not accept this task change."
        }
    }

    private func sendTasks() async throws {
        guard !sendingTasks, !pairing, active, !offline, !suspended else { return }
        let local = try journal()
        sendingTasks = true
        var attempted = Set<String>(), changed = false
        defer {
            sendingTasks = false
            if changed { event(["type":"tasks"]) }
        }
        while active, !offline, !suspended, local.identity == connectionIdentity(),
              let row = try local.workPending().first(where:{ $0["state"] == "queued" && !attempted.contains($0["id"] ?? "") }),
              let id = row["id"], let path = row["path"], let method = row["method"], let payload = row["body"] {
            attempted.insert(id)
            let body = try RemoteStore.object(payload)
            do {
                let receipt = try await object(path, method:method, body:body)
                // Replies create a note; status changes return the task itself.
                let matches = method == "POST"
                    ? (receipt["id"] as? String)?.hasPrefix("N") == true && receipt["question_id"] as? String == body["question_id"] as? String
                    : receipt["id"] as? String == row["task"] && receipt["status"] as? String == body["status"] as? String
                guard local.identity == connectionIdentity(), matches else {
                    throw WorkspaceFailure.invalid("Main returned an unexpected task receipt. The change remains on this device.")
                }
                try local.finishWork(id)
                changed = true
            } catch let failure as MainConnectionFailure {
                guard let status = failure.status, [400,401,403,404,405,409,412,422].contains(status) else { break }
                try local.holdWork(id, message:taskChangeError(status))
                if status == 401 || status == 403 { try local.clearWorkCache() }
                changed = true
            }
        }
    }

    private func work(_ input: [String:Any]) async throws -> [String:Any] {
        guard !pairing, let op = input["operation"] as? [String:Any], let path = op["path"] as? String,
              let method = op["method"] as? String else { throw WorkspaceFailure.invalid("Invalid task operation.") }
        let local = try journal()
        if let scope = input["scope"] as? String {
            let info = connection.info()
            guard let supplied = try? JSONSerialization.jsonObject(with: Data(scope.utf8)) as? [String],
                  supplied == [info["endpoint"] as? String ?? "",info["client_id"] as? String ?? ""] else {
                throw WorkspaceFailure.invalid("The task connection changed. Open Tasks again.")
            }
        }
        if method != "GET" {
            try local.queueWork(path, method:method, body:op["body"] as? [String:Any] ?? [:])
            try await sendTasks()
            return try pendingTasks(discard:nil)
        }

        guard path.range(of:"^(boards(/B[1-9][0-9]{0,18}(/links)?)?|tasks(/T[1-9][0-9]{0,18}(/(links|notes))?)?)$", options:.regularExpression) != nil,
              let query = op["query"] as? [String:String] else { throw WorkspaceFailure.invalid("Invalid task query.") }
        let key = path + "?" + (try RemoteStore.json(query))
        do {
            let value = try await object(path, query:query)
            guard local.identity == connectionIdentity() else { throw WorkspaceFailure.invalid("Main connection changed.") }
            try local.cacheWork(key, data:value)
            return ["data":value]
        } catch {
            guard local.identity == connectionIdentity() else { throw error }
            if let status = (error as? MainConnectionFailure)?.status, (400..<500).contains(status) {
                if status == 401 || status == 403 {
                    try local.clearWorkCache()
                    return ["accessDenied":true]
                }
                throw WorkspaceFailure.invalid(taskChangeError(status))
            }
            if let value = try local.cachedWork(key) { return ["data":value, "cached":true] }
            throw error
        }
    }

    private func startSync() {
        guard active,!offline else { return }
        if !draining { Task { await self.sync() } }
        if !uploading { Task { await self.syncUploads(); await self.syncInbox() } }
    }
    func sync() async {
        guard !draining,active else { return }
        draining = true
        defer { draining = false; event(["type":"sync"]) }
        if !offline { Task { try? await self.sendTasks() } }
        do {
            let store = try journal()
            try store.recoverTreePlacements()
            try store.recoverNotePlacements()
            guard !offline else { return }
            try await ensureSession()
            var count = 0
            var attempted = Set<String>(),failed = false
            while active && !offline,let row = try store.next(excluding:attempted,category:"notes"),count < 24 {
                count += 1
                attempted.insert(row["id"]!)
                do { try await transmit(row) }
                catch {
                    let current = try store.operation(row["id"]!)?["state"]
                    if RemoteStore.isSourceAccepted(current) { continue }
                    let failure = error as? MainConnectionFailure, status = failure?.status
                    if row["kind"] == "edit", failure?.code == "main.invalid_body" || status == 400 || status == 413,
                       try store.holdRefusedEdit(row["id"]!,error:"This version could not be submitted. Correct the open text and save again. The refused copy is retained.") {
                        continue
                    }
                    if let status,[400,403,404,409,412,413,422].contains(status) { try store.state(row["id"]!,"held",error:error.localizedDescription) }
                    else if let current, !["accepted","conflict","held","placement_held"].contains(current) { try store.state(row["id"]!,"queued",error:error.localizedDescription) }
                    networkError(error); failed = true
                    if let status,[400,403,404,409,412,413,422].contains(status) { continue }
                    break
                }
            }
            if count == 24,try store.next(excluding:attempted,category:"notes") != nil { Task { try? await Task.sleep(nanoseconds:100_000_000); await self.sync() } }
            if !failed { lastError = "" }
        } catch { networkError(error) }
    }
    private func transmit(_ row: [String:String]) async throws {
        let store = try journal(), id = row["id"]!, root = row["root"]!, path = row["path"]!, directory = row["directory"] == "1"
        let tree = row["kind"] == "rename" && directory
        let boxID = rootsCache.first { $0["ref"] as? String == root }?["box_id"] as? String
        let prefix = session["operation_prefix"] as? String ?? ""
        guard !prefix.isEmpty else { throw WorkspaceFailure.invalid("Main did not provide this device's operation namespace.") }
        var request: [String:Any]
        if let raw = row["request"],!raw.isEmpty {
            do { request = try RemoteStore.object(raw) }
            catch {
                try store.state(id, "held", error: "The saved request is invalid. Review the retained operation before sending it.")
                return
            }
        }
        else {
            let savedSnapshot = try store.snapshot(root:root,path:path)
            if tree {
                try store.rememberTreeReplica(id,root:root,path:path)
                let operationID = prefix.replacingOccurrences(of:"desktop_",with:"desktop_tree_",options:.anchored)+id
                var input: [String:Any] = ["root":root,"from":path,"to":row["target"]!,"operation_id":operationID,"confirm":false]
                input["box_id"] = boxID
                let plan = try await object("tree-move",method:"POST",body:input)
                guard let hash = plan["plan_hash"] as? String,!hash.isEmpty else { throw WorkspaceFailure.invalid("Main did not return an exact folder-move plan.") }
                request = input; request["confirm"] = true; request["plan_hash"] = hash
            } else if !directory && ["rename","delete"].contains(row["kind"]!) && savedSnapshot == nil {
                let base = try await object("actions",query:["root":root,"path":path])
                guard let file = base["file"] as? [String:Any],let fileID = file["file_id"] as? String,let baseID = base["base_id"] as? String,let generation = base["generation"] as? String else { throw WorkspaceFailure.invalid("Main returned an incomplete file-action binding.") }
                request = ["_route":"actions","root":root,"path":path,"file_id":fileID,"base_id":baseID,"generation":generation,"operation_id":prefix.replacingOccurrences(of:"desktop_",with:"desktop_action_",options:.anchored)+id,"kind":row["kind"]!]
                if row["kind"] == "rename" { request["target"] = row["target"]! }
            } else {
                let base: [String:Any]
                if row["kind"] == "create" || row["kind"] == "mkdir" {
                    base = try await object("note",query:["root":root,"path":path,"directory":directory ? "true" : "false"])
                    guard base["exists"] as? Bool == false else { try store.state(id,"held",error:"The creation destination already exists on Main. Local bytes are retained."); return }
                } else if let value = savedSnapshot,value["moved_binding_stale"] as? Bool != true { base = value }
                else {
                    base = try await object("note",query:["root":root,"path":path,"directory":directory ? "true" : "false"])
                    if let savedSnapshot, savedSnapshot["moved_binding_stale"] as? Bool == true {
                        let oldFile = (savedSnapshot["file"] as? [String:Any])?["file_id"] as? String
                        let newFile = (base["file"] as? [String:Any])?["file_id"] as? String
                        guard let oldFile, !oldFile.isEmpty, oldFile == newFile, base["exists"] as? Bool == true,
                              let oldText = savedSnapshot["text"] as? String, let newText = base["text"] as? String,
                              oldText.utf8.elementsEqual(newText.utf8) else {
                            try store.state(id,"held",error:"Main changed after this path moved. Review both saved versions before rebinding the edit.")
                            return
                        }
                    }
                }
                guard let file = base["file"] as? [String:Any],let fileID = file["file_id"] as? String,let baseID = base["base_id"] as? String,let generation = base["generation"] as? String else { throw WorkspaceFailure.invalid("Main returned an incomplete source binding.") }
                let kind = ["create","mkdir"].contains(row["kind"]!) ? "edit" : row["kind"]!
                request = ["root":root,"path":path,"file_id":fileID,"base_id":baseID,"generation":generation,"operation_id":prefix+id,"kind":kind,"text":row["text"]!,"directory":directory]
                if kind == "rename" { request["target"] = row["target"]! }
            }
            if !tree { request["box_id"] = boxID }
            if let expected = row["expected"], !expected.isEmpty, ["rename","delete"].contains(row["kind"]!) {
                do {
                    let current = try await reviewPathMutation(root:root,path:path,target:row["target"]!,kind:row["kind"]!,expected:expected)
                    guard current == directory else { throw PathReviewFailure(message:"The type of the original path changed.") }
                } catch let failure as PathReviewFailure {
                    try store.state(id,"held",error:failure.message)
                    return
                }
            }
        }
        guard self.store === store else { return }
        do {
            if tree { try store.validateTreeRequest(id,request:request,boxID:boxID) }
            else { try store.validateNoteRequest(id,request:request,boxID:boxID) }
        } catch {
            try store.state(id, "held", error: error.localizedDescription)
            return
        }
        if row["request"] == "" { try store.saveRequest(id, request) }
        let metadata = request["_route"] as? String == "actions"
        var body = request; body.removeValue(forKey:"_route")
        let receipt = try await object(tree ? "tree-move" : metadata ? "actions" : "note",method:"POST",body:body)
        guard let operation = request["operation_id"] as? String, !operation.isEmpty,
              receipt["root"] as? String == root, receipt["operation_id"] as? String == operation else {
            throw WorkspaceFailure.invalid("Main returned another operation's receipt. Pending bytes are retained.")
        }
        let state = receipt["state"] as? String ?? "held"
        if state == "accepted" {
            if tree { try store.acceptTree(id,receipt:receipt,boxID:boxID) }
            else if metadata { try store.acceptMetadata(id,receipt:receipt,boxID:boxID) }
            else { try store.accept(id,receipt:receipt,boxID:boxID) }
            if try store.operation(id)?["state"] == "accepted" {
                if self.store === store {
                    event(["type":"operation","root":root,"path":path,"target":row["target"] ?? "","kind":row["kind"]!,"state":"accepted"])
                }
            }
        } else {
            try store.recordReceipt(id,state:["conflict","held","pending"].contains(state) ? state : "held",receipt:receipt,error:receipt["reason"] as? String ?? "The source operation needs attention.")
            if state == "pending" { throw WorkspaceFailure.invalid("Main has not accepted this saved operation yet. Its exact request is retained.") }
        }
    }

    func create(root: String,path: String,directory: Bool,text: String,id: String) async throws -> [String:Any] {
        try allowWrite(root)
        let store = try journal()
        if try !RemoteStore.isSourceAccepted(store.operation(id)?["state"]) { try stablePath(root,path) }
        let operation = try store.enqueue(id:id,root:root,path:path,kind:directory ? "mkdir" : "create",text:text,directory:directory,expected:"absent")
        if !RemoteStore.isSourceAccepted(operation["state"]) { await sync() }
        var result: [String:Any] = directory ? ["root":root,"path":path,"name":(path as NSString).lastPathComponent,"kind":"directory","size":0,"revision":"directory","writable":true,"source_state":try store.sourceState(root:root,path:path)] : try store.read(root:root,path:path)
        result["pending"] = try store.operation(id)?["state"] != "accepted"
        result["error"] = try store.operation(id)?["error"] ?? ""
        return result
    }
    func mutate(root: String,path: String,target: String,kind: String,expected: String,id: String) async throws -> [String:Any] {
        try allowWrite(root)
        if root == "storage" && kind == "delete" { throw WorkspaceFailure.invalid("Storage originals cannot be removed here.") }
        if kind == "rename" { try RemoteStore.validateMove(from:path,to:target) }
        let store = try journal()
        if let prior = try store.operation(id) {
            guard prior["root"] == root, prior["path"] == path, prior["target"] == target, prior["kind"] == kind,
                  prior["expected"] == expected || prior["expected"] == "" else {
                throw WorkspaceFailure.invalid("That saved-operation ID belongs to different work.")
            }
            if ["queued","sending","pending"].contains(prior["state"] ?? "") { await sync() }
            return ["operation_id":id,"state":try store.operation(id)?["state"] ?? "queued","error":try store.operation(id)?["error"] ?? "","root":root,"path":path,"target":target]
        }
        let retrying = kind == "rename" ? try store.rejectedFileRenames(root:root,path:path,target:target) : []
        try stablePath(root,path,excluding:retrying)
        if !target.isEmpty { try stablePath(root,target,excluding:retrying) }
        let locks = [(root:root,path:path)] + (target.isEmpty ? [] : [(root:root,path:target)])
        moving.append(contentsOf:locks)
        defer { for lock in locks { if let index = moving.firstIndex(where: { $0.root == lock.root && $0.path == lock.path }) { moving.remove(at:index) } } }
        guard (try store.allPending()).allSatisfy({ $0["root"] != root || retrying.contains($0["id"]!) || !($0["path"] == path || $0["path"]!.hasPrefix(path+"/")) }) else { throw WorkspaceFailure.invalid("Sync or resolve this folder's pending edits before moving or removing it.") }
        let directory = try await reviewPathMutation(root:root,path:path,target:target,kind:kind,expected:expected)
        guard self.store === store else { throw WorkspaceFailure.invalid("The device connection changed before the operation was saved.") }
        if kind == "rename", !directory {
            if try store.snapshot(root:root,path:target) != nil {
                let destination = try await object("note",query:["root":root,"path":target])
                guard self.store === store else { throw WorkspaceFailure.invalid("The device connection changed before the operation was saved.") }
                if destination["exists"] as? Bool == false {
                    try store.observeMoveDestination(root:root,path:target,note:destination)
                }
            }
            try store.enqueueFileRename(id:id,root:root,path:path,target:target,expected:expected,retrying:retrying)
        } else {
            guard retrying.isEmpty else { throw PathReviewFailure(message:"The type of the original path changed. Review it before retrying.") }
            _ = try store.enqueue(id:id,root:root,path:path,kind:kind,target:target,directory:directory,expected:expected)
        }
        await sync()
        return ["operation_id":id,"state":try store.operation(id)?["state"] ?? "queued","error":try store.operation(id)?["error"] ?? "","root":root,"path":path,"target":target]
    }

    private func reviewPathMutation(root: String,path: String,target: String,kind: String,expected: String) async throws -> Bool {
        let review = try await object("review",query:["root":root,"path":path,"action":kind == "rename" ? "move" : "delete","to_root":kind == "rename" ? root : "","to_path":target])
        guard review["decision"] as? String == "ordinary" || review["decision"] as? String == "allow" else {
            if review["decision"] as? String == "relocate_project" {
                throw PathReviewFailure(message:"Move this registered folder from Loom desktop so its project binding moves with it.")
            }
            throw PathReviewFailure(message:"This location is protected by its owning service.")
        }
        guard !expected.isEmpty, review["source_revision"] as? String == expected, let sourceKind = review["source_kind"] as? String else {
            throw PathReviewFailure(message:"The original changed. Review the current source path before retrying.")
        }
        let directory = sourceKind == "directory"
        if directory && kind == "delete" {
            let page = try await object("entries",query:["root":root,"path":path,"limit":"1"])
            guard let entries = page["entries"] as? [[String:Any]], entries.isEmpty, page["has_more"] as? Bool == false else {
                throw PathReviewFailure(message:"Populated-folder recovery removal remains a desktop action.")
            }
        }
        return directory
    }
    private var searchTasks: [String:Task<[String:Any],Error>] = [:]

    func search(root: String,query: String,contents: Bool,cursor: String = "",folder: String? = nil) async throws -> [String:Any] {
        let descriptor = rootsCache.first { $0["ref"] as? String == root }
        let scope = folder ?? descriptor?["path"] as? String ?? ""
        guard RemoteStore.validPath(scope, empty:true) else { throw WorkspaceFailure.invalid("Invalid search folder.") }
        if contents {
            return try journal().searchCachedText(root:root,folder:scope,query:query)
        }
        let result = try await object("search",query:["root":root,"path":scope,"query":query,"cursor":cursor,"limit":"50"])
        try Task.checkCancellation()
        let current = rootsCache.first { $0["ref"] as? String == root }
        let identityKeys = ["box_id","box_key","source_path","path"]
        guard current?["available"] as? Bool != false,
              identityKeys.allSatisfy({ (current?[$0] as? String) == (descriptor?[$0] as? String) }) else {
            throw WorkspaceFailure.invalid("Search scope changed. Run the search again.")
        }
        return ["items":(result["entries"] as? [[String:Any]] ?? result["items"] as? [[String:Any]] ?? []).map { normalized($0,root:root) },
                "complete":!(result["has_more"] as? Bool ?? false) && result["coverage"] as? String == "complete",
                "next_cursor":result["next_cursor"] as? String ?? "","origin":"main"]
    }

    private func requestSearch(root: String,input: [String:Any]) async throws -> [String:Any] {
        let query = input["query"] as? String ?? "", contents = input["contents"] as? Bool ?? false
        let cursor = input["cursor"] as? String ?? "", folder = input["path"] as? String
        guard let id = input["search_id"] as? String else {
            return try await search(root:root,query:query,contents:contents,cursor:cursor,folder:folder)
        }
        guard UUID(uuidString:id) != nil, searchTasks[id] == nil, searchTasks.count < 8 else {
            throw WorkspaceFailure.invalid("Search is busy. Try again.")
        }
        let task = Task { try await search(root:root,query:query,contents:contents,cursor:cursor,folder:folder) }
        searchTasks[id] = task
        defer { searchTasks[id] = nil }
        return try await task.value
    }
    func cachedFiles(root: String) throws -> [[String:Any]] { try journal().cachedFiles(root:root) }

    private func cachedAsset(root: String,path: String,revision: String) throws -> URL {
        let directory = cache.appendingPathComponent(RemoteStore.hash(Data(((connection.info()["client_id"] as? String ?? "")+root).utf8)))
        try FileManager.default.createDirectory(at:directory,withIntermediateDirectories:true)
        return directory.appendingPathComponent(RemoteStore.hash(Data((path+"\u{0}"+revision).utf8))+"."+(path as NSString).pathExtension)
    }

    private func retainAsset(_ location: URL) {
        displayedAssets.insert(location)
        try? FileManager.default.setAttributes([.modificationDate:Date()],ofItemAtPath:location.path)
    }
    private func trimCache(reserving bytes: Int64) throws {
        let files = FileManager.default,keys: Set<URLResourceKey> = [.isRegularFileKey,.isSymbolicLinkKey,.fileSizeKey,.contentModificationDateKey]
        let available = (try? cache.resourceValues(forKeys:[.volumeAvailableCapacityForImportantUsageKey]).volumeAvailableCapacityForImportantUsage) ?? 0
        // Only disposable originals are evicted. Native replicas, staged
        // uploads, pending payloads and recovery history live elsewhere.
        let budget = max(Int64(64*1024*1024),min(Int64(2*1024*1024*1024),available/10))
        var candidates: [(URL,Int64,Date)] = [],total: Int64 = bytes
        for directory in (try? files.contentsOfDirectory(at:cache,includingPropertiesForKeys:[.isDirectoryKey,.isSymbolicLinkKey])) ?? [] {
            let values = try directory.resourceValues(forKeys:[.isDirectoryKey,.isSymbolicLinkKey])
            guard values.isDirectory == true,values.isSymbolicLink != true else { continue }
            for file in try files.contentsOfDirectory(at:directory,includingPropertiesForKeys:Array(keys)) {
                let value = try file.resourceValues(forKeys:keys)
                guard value.isRegularFile == true,value.isSymbolicLink != true,file.deletingPathExtension().lastPathComponent.count == 64 else { continue }
                let size = Int64(value.fileSize ?? 0); total += size
                if !displayedAssets.contains(file) { candidates.append((file,size,value.contentModificationDate ?? .distantPast)) }
            }
        }
        for (file,size,_) in candidates.sorted(by: { $0.2 < $1.2 }) where total > budget { try files.removeItem(at:file); total -= size }
    }

    func asset(root: String,path: String,inboxRevision: String? = nil) async throws -> [String:Any] {
        let metadata: [String:Any]
        if let inboxRevision {
            metadata = try await inboxStat(root:root,path:path,revision:inboxRevision)
        } else { metadata = try await stat(root:root,path:path) }
        guard metadata["kind"] as? String == "file",let revision = metadata["revision"] as? String else { throw WorkspaceFailure.invalid("Choose a regular remote file.") }
        let destination = try cachedAsset(root:root,path:path,revision:revision),directory = destination.deletingLastPathComponent()
        if FileManager.default.fileExists(atPath:destination.path) { retainAsset(destination); return ["url":destination.absoluteString,"entry":metadata,"availability":"cached"] }
        try requireNetwork()
        let size = (metadata["size"] as? NSNumber)?.int64Value ?? 0
        guard size <= 512 * 1024 * 1024 else { throw WorkspaceFailure.invalid("This first mobile client previews files up to 512 MiB on demand. The original stays on Main.") }
        try trimCache(reserving:size)
        let available = try? directory.resourceValues(forKeys:[.volumeAvailableCapacityForImportantUsageKey]).volumeAvailableCapacityForImportantUsage
        if let available,available < size + 256 * 1024 * 1024 { throw WorkspaceFailure.invalid("Free more device space before caching this file. Notes and pending edits were not removed.") }
        _ = try await connection.download(root:root,path:path,revision:revision,destination:destination,maxBytes:512 * 1024 * 1024,enhancedRevision:inboxRevision != nil)
        let after = try await (inboxRevision != nil ? inboxStat(root:root,path:path,revision:revision) : object("stat",query:["root":root,"path":path]))
        guard after["revision"] as? String == revision else { throw WorkspaceFailure.invalid("The remote file changed during transfer. Reopen its current revision; no note was changed.") }
        retainAsset(destination)
        return ["url":destination.absoluteString,"entry":metadata,"availability":"cached"]
    }

    func importFile(_ source: URL,root: String,folder: String) async throws -> [String:Any] {
        try allowWrite(root)
        guard root != "storage" else { throw WorkspaceFailure.invalid("Choose a Box to import an attachment.") }
        try stablePath(root,folder)
        guard RemoteStore.validPath(folder,empty:true),source.standardizedFileURL.path.hasPrefix(base.standardizedFileURL.appendingPathComponent("uploads").path+"/") else { throw WorkspaceFailure.invalid("Use a durably staged selected attachment.") }
        let id = UUID().uuidString
        try queueStagedUpload(source,root:root,path:folder.isEmpty ? source.lastPathComponent : folder+"/"+source.lastPathComponent,id:id)
        await syncUploads()
        guard let saved = try journal().operation(id),saved["state"] == "accepted",let receipt = try? RemoteStore.object(saved["receipt"]!),let accepted = receipt["path"] as? String else { return ["root":root,"path":folder.isEmpty ? source.lastPathComponent : folder+"/"+source.lastPathComponent,"name":source.lastPathComponent,"source_state":"queued"] }
        var result = try await stat(root:root,path:accepted); result["source_state"] = "accepted"
        return result
    }

    func queueStagedUpload(_ source: URL, root: String, path: String, id: String, box: String? = nil) throws {
        let store = try journal()
        if try store.operation(id) != nil { return }
        let handle = try FileHandle(forReadingFrom:source)
        defer { try? handle.close() }
        var hash = SHA256(), size: Int64 = 0
        while let bytes = try handle.read(upToCount:1024*1024),!bytes.isEmpty {
            size += Int64(bytes.count)
            guard size <= 64*1024*1024 else { throw WorkspaceFailure.invalid("Choose attachments up to 64 MiB.") }
            hash.update(data:bytes)
        }
        var metadata: [String:Any] = ["staging":source.path,"size":size,"hash":"sha256:"+hash.finalize().map { String(format:"%02x",$0) }.joined()]
        if let box { metadata["box_id"] = box }
        _ = try store.enqueue(id:id,root:root,path:path,kind:"upload",text:try RemoteStore.json(metadata))
    }

    func syncUploads() async {
        guard !uploading,active,!offline,!suspended,Date() >= uploadRetryAt else { return }
        uploading = true; defer { uploading = false }
        do {
            try await ensureSession()
            let store = try journal()
            var attempted = Set<String>()
            uploads: while active && !offline && !suspended,let row = try store.next(excluding:attempted,category:"uploads") {
                let id = row["id"]!,root = row["root"]!,path = row["path"]!; attempted.insert(id)
                do {
                    let metadata = try RemoteStore.object(row["text"]!),source = URL(fileURLWithPath:metadata["staging"] as! String)
                    var request: [String:Any]
                    if let box = metadata["box_id"] as? String {
                        guard store.identity == connectionIdentity(), rootsCache.contains(where: {
                            $0["ref"] as? String == root && $0["box_id"] as? String == box && $0["writable"] as? Bool == true
                        }) else { throw WorkspaceFailure.invalid("The saved Inbox upload belongs to a different Box or pairing.") }
                    }
                    if let raw = row["request"],!raw.isEmpty { request = try RemoteStore.object(raw) }
                    else {
                        guard let prefix = session["operation_prefix"] as? String else { throw WorkspaceFailure.invalid("Missing device upload identity.") }
                        request = ["id":prefix.replacingOccurrences(of:"desktop_",with:"desktop_upload_",options:.anchored)+id,"root":root,"path":path,"hash":metadata["hash"]!,"size":metadata["size"]!,"collision":"keep_both"]
                        if let box = metadata["box_id"] { request["box_id"] = box }
                        try store.saveRequest(id,request)
                    }
                    let uploadID = request["id"] as! String
                    var receipt = try await object("uploads",method:"POST",query:["action":"begin"],body:request)
                    let size = (metadata["size"] as! NSNumber).int64Value
                    var offset = (receipt["offset"] as? NSNumber)?.int64Value ?? 0
                    guard offset >= 0,offset <= size else { throw WorkspaceFailure.invalid("Main returned an invalid upload position.") }
                    if !["accepted","skipped"].contains(receipt["state"] as? String ?? "") {
                        if offset < size {
                            guard let handle = try? FileHandle(forReadingFrom:source) else {
                                try store.state(id,"held",error:"The staged file cannot be opened. Its saved upload request is retained.")
                                continue uploads
                            }
                            defer { try? handle.close() }
                            try handle.seek(toOffset:UInt64(offset))
                            while offset < size {
                                try requireNetwork()
                                guard let bytes = try? handle.read(upToCount:Int(min(1024*1024,size-offset))), !bytes.isEmpty else {
                                    try store.state(id,"held",error:"The staged upload is incomplete. Its remaining data is preserved.")
                                    continue uploads
                                }
                                receipt = try await connection.uploadChunk(id:uploadID,offset:offset,bytes:bytes)
                                let next = (receipt["offset"] as? NSNumber)?.int64Value ?? -1
                                guard next == offset+Int64(bytes.count) else { throw WorkspaceFailure.invalid("Main returned an unrelated chunk receipt.") }
                                offset = next
                                try store.recordReceipt(id,state:"sending",receipt:receipt)
                            }
                        }
                        receipt = try await object("uploads",method:"POST",query:["action":"complete","id":uploadID])
                    }
                    guard receipt["state"] as? String == "accepted",let intent = receipt["intent"] as? [String:Any],intent["id"] as? String == uploadID,intent["root"] as? String == root,intent["hash"] as? String == request["hash"] as? String,let actual = receipt["path"] as? String else { try store.recordReceipt(id,state:"held",receipt:receipt,error:"The import was not accepted; staged bytes are retained."); continue }
                    try store.recordReceipt(id,state:"accepted",receipt:receipt)
                    try store.invalidatePages(root:root,paths:[actual])
                    event(["type":"operation","root":root,"path":actual,"kind":"upload","state":"accepted"])
                    let entry = try await stat(root:root,path:actual)
                    if let revision = entry["revision"] as? String {
                        let destination = try cachedAsset(root:root,path:actual,revision:revision)
                        if !FileManager.default.fileExists(atPath:destination.path) { try FileManager.default.copyItem(at:source,to:destination) }
                    }
                } catch {
                    if try store.operation(id)?["state"] == "accepted" { continue }
                    let status = (error as? MainConnectionFailure)?.status
                    if let status, [400,403,404,409,412,413,415,422].contains(status) {
                        try store.state(id,"held",error:error.localizedDescription)
                        continue
                    }
                    try store.state(id,"queued",error:error.localizedDescription)
                    if status == 429 || status == 503 { uploadRetryAt = Date().addingTimeInterval(30) }
                    networkError(error)
                    break
                }
            }
        } catch { networkError(error) }
        event(["type":"sync"])
    }

    func shareURL(root: String,path: String) async throws -> URL {
        let local = try journal().fileURL(root:root,path:path)
        if FileManager.default.fileExists(atPath:local.path) { return local }
        let value = try await asset(root:root,path:path)
        guard let raw = value["url"] as? String,let result = URL(string:raw) else { throw WorkspaceFailure.invalid("The chosen file is not available to share.") }
        return result
    }

    func retainedCopy(_ id: String, root: String) throws -> URL {
        try journal().retainedCopy(id,root:root)
    }

    private func review(root: String,path: String) async throws -> [String:Any] {
        let local = try journal().read(root:root,path:path),remote = try await object("note",query:["root":root,"path":path])
        return ["local_text":local["text"]!,"local_revision":local["revision"]!,"remote_text":remote["text"] ?? "","base_id":remote["base_id"] ?? "","exists":remote["exists"] ?? false]
    }
    private func resolve(root: String,path: String,baseID: String,localRevision: String,keepLocal: Bool) async throws -> [String:Any] {
        try allowWrite(root)
        let remote = try await object("note",query:["root":root,"path":path])
        guard remote["base_id"] as? String == baseID else { throw WorkspaceFailure.invalid("Main changed during review. Reopen the comparison; neither version was replaced.") }
        _ = try journal().reviewedResolution(root:root,path:path,remote:remote,localRevision:localRevision,keepLocal:keepLocal)
        startSync(); event(["type":"file","root":root,"path":path])
        return try journal().read(root:root,path:path)
    }

    private func bootstrap() async throws -> [String:Any] {
        #if DEBUG
        let source = base.appendingPathComponent("pairing-request.json")
        if connection.info()["connectedConfigured"] as? Bool != true,FileManager.default.fileExists(atPath:source.path) {
            do { _ = try await pairFile(source) }
            catch { networkError(error); throw error }
            // This consumed one-use invitation is owned transient provisioning,
            // never a note, pending edit or saved credential export.
            try FileManager.default.removeItem(at:source)
        }
        #endif
        if connection.info()["connectedConfigured"] as? Bool == true,!offline { try await ensureSession(); _ = try await roots(); startSync() }
        return try status()
    }

    func request(_ action: String,input: [String:Any]) async throws -> [String:Any] {
        let root = input["root"] as? String ?? "",path = input["path"] as? String ?? ""
        switch action {
        case "bootstrap": return try await bootstrap()
        case "roots":
            let visible = try await roots(refresh:input["refresh"] as? Bool ?? false)
            return ["roots":visible,"connectedConfigured":connection.info()["connectedConfigured"] as? Bool == true,
                    "draft_scope":connectionIdentity() ?? ""]
        case "mainStatus": return try status()
        case "inbox":
            guard let operation = input["operation"] as? [String:Any] else {
                throw WorkspaceFailure.invalid("Invalid Inbox operation.")
            }
            return try await inboxRequest(operation)
        case "work": return try await work(input)
        case "workPending":
            if input["retry"] as? Bool == true { try await sendTasks() }
            return try pendingTasks(discard:input["discard"] as? String)
        case "workOffline": return try await setOffline(input["offline"] as? Bool ?? false)
        case "sync": await sync(); await syncUploads(); await syncInbox(); return try status()
        case "retry":
            let id = input["id"] as? String ?? "",store = try journal()
            if let row = try store.operation(id), row["state"] == "held",
               row["kind"] == "upload" || (row["request"] == "" && ["create","mkdir"].contains(row["kind"] ?? "")) { try store.state(id,"queued") }
            await sync(); await syncUploads(); return try status()
        case "refusedEdit": return ["text":try journal().refusedEditText(input["id"] as? String ?? "")]
        case "watch": try watch(root:root,paths:input["paths"] as? [String] ?? []); return [:]
        case "cachedFiles": return ["entries":try cachedFiles(root:root)]
        case "review": return try await review(root:root,path:path)
        case "resolve": return try await resolve(root:root,path:path,baseID:input["base_id"] as? String ?? "",localRevision:input["local_revision"] as? String ?? "",keepLocal:input["keep_local"] as? Bool ?? false)
        case "list": return try await list(root:root,path:path,cursor:input["cursor"] as? String ?? "",refresh:input["refresh"] as? Bool ?? false)
        case "read":
            if let revision = input["inbox_revision"] as? String {
                return try await readInboxOriginal(root:root,path:path,revision:revision)
            }
            return try await read(root:root,path:path,refresh:input["refresh"] as? Bool ?? false)
        case "applyRefresh": return try applyRefresh(root:root,path:path,id:input["candidate_id"] as? String ?? "",revision:input["expected_revision"] as? String ?? "")
        case "stat": return try await stat(root:root,path:path)
        case "asset": return try await asset(root:root,path:path,inboxRevision:input["inbox_revision"] as? String)
        case "save":
            guard let text = input["text"] as? String,let expected = input["expected_revision"] as? String,let id = input["operation_id"] as? String else { throw WorkspaceFailure.invalid("Save requires exact text, local revision and operation identity.") }
            return try save(root:root,path:path,text:text,expected:expected,id:id)
        case "create": return try await create(root:root,path:path,directory:input["directory"] as? Bool ?? false,text:input["text"] as? String ?? "",id:input["operation_id"] as? String ?? "")
        case "move","remove": return try await mutate(root:root,path:path,target:input["target"] as? String ?? "",kind:action == "move" ? "rename" : "delete",expected:input["expected_revision"] as? String ?? "",id:input["operation_id"] as? String ?? "")
        case "search": return try await requestSearch(root:root,input:input)
        case "cancelSearch":
            if let id = input["search_id"] as? String { searchTasks[id]?.cancel() }
            return [:]
        case "paths":
            let source = rootsCache.first { $0["ref"] as? String == root }?["source_path"] as? String ?? ""
            guard RemoteStore.validPath(path) else { throw WorkspaceFailure.invalid("Invalid resource path.") }
            let local = try? journal().fileURL(root:root,path:path)
            return ["remote_path":source.isEmpty ? "" : (source as NSString).appendingPathComponent(path),"local_path":local.map { FileManager.default.fileExists(atPath:$0.path) ? $0.path : "" } ?? ""]
        default: throw WorkspaceFailure.invalid("This Main action is not available on the mobile client yet.")
        }
    }
}
