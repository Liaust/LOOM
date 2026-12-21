import UIKit
import Capacitor
import UniformTypeIdentifiers
import WebKit
import PhotosUI

@objc(LoomBridgeViewController)
final class LoomBridgeViewController: CAPBridgeViewController, UIScrollViewDelegate {
    override func capacitorDidLoad() {
        bridge?.registerPluginInstance(LoomWorkspacePlugin())
        webView?.scrollView.contentInsetAdjustmentBehavior = .never
        webView?.scrollView.isScrollEnabled = false
        webView?.scrollView.bounces = false
        webView?.scrollView.delegate = self
        if #available(iOS 16.4, *) {
            #if DEBUG
            webView?.isInspectable = true
            #endif
        }
    }
    override var preferredStatusBarStyle: UIStatusBarStyle { .lightContent }
    func scrollViewDidScroll(_ scrollView: UIScrollView) {
        // The document editor owns scrolling. WebKit's outer focus scrolling
        // must not move the navigation or safe-area chrome under the status bar.
        if scrollView.contentOffset != .zero { scrollView.setContentOffset(.zero, animated: false) }
    }
}

@objc(LoomWorkspacePlugin)
public final class LoomWorkspacePlugin: CAPPlugin, CAPBridgedPlugin, UIDocumentPickerDelegate, PHPickerViewControllerDelegate {
    public let identifier = "LoomWorkspacePlugin"
    public let jsName = "LoomWorkspace"
    public let pluginMethods: [CAPPluginMethod] = [
        CAPPluginMethod(name: "request", returnType: CAPPluginReturnPromise),
        CAPPluginMethod(name: "pick", returnType: CAPPluginReturnPromise),
        CAPPluginMethod(name: "share", returnType: CAPPluginReturnPromise)
        ,CAPPluginMethod(name: "connect", returnType: CAPPluginReturnPromise)
        ,CAPPluginMethod(name: "appearance", returnType: CAPPluginReturnPromise)
    ]
    private let queue = DispatchQueue(label: "org.example.loom.ios.workspace", qos: .userInitiated)
    private var store: WorkspaceStore?
    private var remote: MainWorkspace?
    private var pickerCall: CAPPluginCall?
    private var pickerFolder = ""
    private var pickerRoot = "device-drafts"
    private var connectionPicker = false
    private var appearancePicker = false
    private var keyboardObservers: [NSObjectProtocol] = []

    private func workspace() throws -> WorkspaceStore {
        if let store { return store }
        let support = try FileManager.default.url(for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true)
        let created = try WorkspaceStore(base: support.appendingPathComponent("Workspace", isDirectory: true))
        store = created
        return created
    }

    private func mainWorkspace() throws -> MainWorkspace {
        if let remote { return remote }
        let local = try workspace()
        let owner = MainWorkspace(base:local.base) { [weak self] value in
            DispatchQueue.main.async { self?.notifyListeners("main",data:value) }
        }
        remote = owner
        return owner
    }

    public override func load() {
        let center = NotificationCenter.default
        keyboardObservers.append(center.addObserver(forName: UIResponder.keyboardWillChangeFrameNotification, object: nil, queue: .main) { [weak self] event in
            guard let self, let view = self.bridge?.viewController?.view else { return }
            let end = (event.userInfo?[UIResponder.keyboardFrameEndUserInfoKey] as? NSValue)?.cgRectValue ?? .zero
            let overlap = max(0, view.bounds.maxY - view.convert(end, from: nil).minY)
            self.notifyListeners("keyboard", data: ["height": overlap, "viewport_height": view.bounds.height, "safe_top": view.safeAreaInsets.top, "safe_bottom": view.safeAreaInsets.bottom])
        })
        keyboardObservers.append(center.addObserver(forName: UIApplication.willResignActiveNotification, object: nil, queue: .main) { [weak self] _ in
            self?.notifyListeners("lifecycle", data: ["active": false])
            self?.queue.async { guard let owner = try? self?.mainWorkspace() else { return }; Task { await owner.lifecycle(false) } }
        })
        keyboardObservers.append(center.addObserver(forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main) { [weak self] _ in
            self?.notifyListeners("lifecycle", data: ["active": true])
            self?.queue.async { guard let owner = try? self?.mainWorkspace() else { return }; Task { await owner.lifecycle(true) } }
        })
    }

    deinit { for observer in keyboardObservers { NotificationCenter.default.removeObserver(observer) } }

    @objc public func request(_ call: CAPPluginCall) {
        if call.getString("action") == "openInboxLink" {
            guard let raw = call.getString("url"), let url = URL(string:raw),
                  let scheme = url.scheme?.lowercased(), ["https","http"].contains(scheme),
                  url.host != nil else { call.reject("Invalid web link."); return }
            DispatchQueue.main.async {
                UIApplication.shared.open(url,options:[:]) { opened in
                    if opened { call.resolve() } else { call.reject("Unable to open this link.") }
                }
            }
            return
        }
        if ["layout", "dismissKeyboard"].contains(call.getString("action") ?? "") {
            DispatchQueue.main.async {
                guard let view = self.bridge?.viewController?.view else { call.reject("Workspace view is not ready."); return }
                if call.getString("action") == "dismissKeyboard" { view.endEditing(true) }
                call.resolve(["viewport_height": view.bounds.height, "safe_top": view.safeAreaInsets.top, "safe_bottom": view.safeAreaInsets.bottom])
            }
            return
        }
        let action = call.getString("action") ?? ""
        let fileRead = ["read", "list", "stat", "asset", "search"].contains(action)
        let remoteAction = ["roots","work","workPending","mainStatus","workOffline","sync","watch","bootstrap","resolve","inbox"].contains(action) || (call.getString("root") ?? "device-drafts") != "device-drafts"
        if remoteAction {
            let input = call.options as? [String:Any] ?? [:]
            queue.async {
                do {
                    let owner = try self.mainWorkspace()
                    Task {
                        do {
                            if action == "copyPath" {
                                let value = try await owner.request("paths",input:input)
                                let path = value[call.getBool("local") == true ? "local_path" : "remote_path"] as? String ?? ""
                                guard !path.isEmpty else { throw WorkspaceFailure.invalid("That path is not available on this device.") }
                                DispatchQueue.main.async { UIPasteboard.general.string = path; call.resolve([:]) }
                            } else { call.resolve(try await owner.request(action,input:input)) }
                        } catch {
                            let code = (error as? WorkspaceFailure)?.code ?? (fileRead ? (error as? MainConnectionFailure)?.code : nil)
                            call.reject(error.localizedDescription, code ?? "workspace.operation_failed")
                        }
                    }
                } catch { call.reject(error.localizedDescription) }
            }
            return
        }
        queue.async {
            do {
                let store = try self.workspace()
                let action = call.getString("action") ?? ""
                try store.validateRoot(call.getString("root") ?? "device-drafts")
                let path = call.getString("path") ?? "", id = call.getString("operation_id") ?? ""
                let expected = call.getString("expected_revision") ?? ""
                let output: [String: Any]
                switch action {
                case "list": output = try store.list(path)
                case "read": output = try store.read(path)
                case "stat": output = try store.entry(path)
                case "save":
                    guard let text = call.getString("text"), !expected.isEmpty else { throw WorkspaceFailure.invalid("A save requires its actual text and expected revision.") }
                    output = try store.save(path, text: text, expected: expected, id: id)
                case "create": output = try store.create(path, directory: call.getBool("directory") ?? false, text: call.getString("text") ?? "", id: id)
                case "move": output = try store.move(path, to: call.getString("target") ?? "", expected: expected, id: id)
                case "remove": output = try store.remove(path, expected: expected, id: id)
                case "status": output = try store.status()
                case "session": output = try store.session()
                case "saveSession": try store.saveSession(call.getObject("value") ?? [:]); output = [:]
                case "search": output = try store.search(call.getString("query") ?? "", contents: call.getBool("contents") ?? false, folder: path)
                case "restore": output = try store.restore(call.getString("recovery_id") ?? "")
                case "asset":
                    let file = try store.entry(path)
                    guard file["kind"] as? String == "file" else { throw WorkspaceFailure.invalid("Choose a regular attachment.") }
                    output = ["entry": file, "url": try store.url(path).absoluteString]
                case "copyPath":
                    let value = try store.url(path).path
                    DispatchQueue.main.async { UIPasteboard.general.string = value }
                    output = [:]
                default: throw WorkspaceFailure.invalid("That operation is not available in this client.")
                }
                call.resolve(output)
            } catch {
                let failure = error as NSError
                let missing = fileRead && failure.domain == NSCocoaErrorDomain && [NSFileNoSuchFileError, NSFileReadNoSuchFileError].contains(failure.code)
                let code = (error as? WorkspaceFailure)?.code ?? (missing ? "workspace.file_missing" : "workspace.operation_failed")
                call.reject(error.localizedDescription, code)
            }
        }
    }

    @objc public func pick(_ call: CAPPluginCall) {
        DispatchQueue.main.async {
            guard self.pickerCall == nil else { call.reject("An import picker is already open."); return }
            self.pickerCall = call; self.pickerFolder = call.getString("folder") ?? ""; self.pickerRoot = call.getString("root") ?? "device-drafts"; self.connectionPicker = false
            if call.getString("kind") == "photos" {
                var configuration = PHPickerConfiguration()
                configuration.filter = .images; configuration.selectionLimit = 10
                if call.getBool("inbox") == true { configuration.selection = .ordered }
                let picker = PHPickerViewController(configuration: configuration)
                picker.delegate = self; self.bridge?.viewController?.present(picker, animated: true)
                return
            }
            let picker = UIDocumentPickerViewController(forOpeningContentTypes: [.item], asCopy: true)
            picker.allowsMultipleSelection = true; picker.delegate = self
            self.bridge?.viewController?.present(picker, animated: true)
        }
    }

    @objc public func connect(_ call: CAPPluginCall) {
        DispatchQueue.main.async {
            guard self.pickerCall == nil else { call.reject("Finish the current picker first."); return }
            self.pickerCall = call; self.connectionPicker = true
            let picker = UIDocumentPickerViewController(forOpeningContentTypes:[.json],asCopy:true)
            picker.delegate = self; self.bridge?.viewController?.present(picker,animated:true)
        }
    }

    @objc public func appearance(_ call: CAPPluginCall) {
        if call.getString("action") == "import" {
            DispatchQueue.main.async {
                guard self.pickerCall == nil else { call.reject("Finish the current picker first."); return }
                self.pickerCall = call; self.appearancePicker = true; self.connectionPicker = false
                let picker = UIDocumentPickerViewController(forOpeningContentTypes:[.json],asCopy:true)
                picker.delegate = self; self.bridge?.viewController?.present(picker,animated:true)
            }
        } else if call.getString("action") == "status" {
            queue.async {
                do {
                    let workspace = try self.workspace(), owner = AppearanceStore(base:workspace.base)
                    #if DEBUG
                    let invitation = workspace.base.appendingPathComponent("appearance-request.json")
                    if FileManager.default.fileExists(atPath:invitation.path) {
                        let result = try owner.importFile(invitation)
                        // Owned development provisioning, never notes or a saved user export.
                        try FileManager.default.removeItem(at:invitation)
                        call.resolve(result); return
                    }
                    #endif
                    let preset = Bundle.main.url(forResource:"LoomPrivateAppearance",withExtension:"json")
                    call.resolve(try owner.status(bundledPack:preset))
                } catch { call.reject(error.localizedDescription) }
            }
        } else { call.reject("Unknown appearance operation.") }
    }

    public func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
        pickerCall?.resolve(["items": [],"cancelled":true]); pickerCall = nil; appearancePicker = false; connectionPicker = false
    }

    public func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt urls: [URL]) {
        guard let call = pickerCall else { return }
        pickerCall = nil; let folder = pickerFolder, root = pickerRoot, pairing = connectionPicker, theming = appearancePicker
        connectionPicker = false; appearancePicker = false
        queue.async {
            do {
                if theming {
                    guard urls.count == 1 else { throw WorkspaceFailure.invalid("Choose one private Loom appearance pack.") }
                    let source = urls[0], access = source.startAccessingSecurityScopedResource()
                    defer { if access { source.stopAccessingSecurityScopedResource() } }
                    call.resolve(try AppearanceStore(base:self.workspace().base).importFile(source)); return
                }
                if pairing {
                    guard urls.count == 1 else { throw WorkspaceFailure.invalid("Choose one operator-issued connection file.") }
                    let owner = try self.mainWorkspace(), source = urls[0]
                    let access = source.startAccessingSecurityScopedResource()
                    Task {
                        defer { if access { source.stopAccessingSecurityScopedResource() } }
                        do { call.resolve(["client":try await owner.pairFile(source)]) }
                        catch { call.reject(error.localizedDescription) }
                    }
                    return
                }
                if root != "device-drafts" {
                    let owner = try self.mainWorkspace()
                    if call.getBool("inbox") == true {
                        guard urls.count <= 16 else { throw WorkspaceFailure.invalid("Attach up to sixteen files to one message.") }
                        var successful: [URL] = [], errors: [String] = []
                        for source in urls {
                            let access = source.startAccessingSecurityScopedResource()
                            defer { if access { source.stopAccessingSecurityScopedResource() } }
                            do { successful.append(try self.stageImport(source)) }
                            catch { errors.append(source.lastPathComponent+": "+error.localizedDescription) }
                        }
                        let files = successful, failures = errors
                        Task {
                            do {
                                let draft = try await owner.stageInbox(files,taskSheet:call.getBool("taskSheet") == true)
                                if failures.isEmpty { call.resolve(draft) }
                                else { call.reject(failures.joined(separator:"\n")) }
                            } catch { call.reject(error.localizedDescription) }
                        }
                    } else {
                        let staged = try urls.map { source -> URL in
                            let access = source.startAccessingSecurityScopedResource()
                            defer { if access { source.stopAccessingSecurityScopedResource() } }
                            return try self.stageImport(source)
                        }
                        Task { await self.finishRemoteImport(owner,files:staged,root:root,folder:folder,call:call) }
                    }
                    return
                }
                let store = try self.workspace()
                guard urls.count <= 20 else { throw WorkspaceFailure.invalid("Import up to 20 files at a time.") }
                var results: [[String: Any]] = [], errors: [String] = []
                for source in urls {
                    let access = source.startAccessingSecurityScopedResource()
                    defer { if access { source.stopAccessingSecurityScopedResource() } }
                    do { results.append(try store.importFile(source, folder: folder)) }
                    catch { errors.append(source.lastPathComponent + ": " + error.localizedDescription) }
                }
                call.resolve(["items": results, "errors": errors])
            } catch { call.reject(error.localizedDescription) }
        }
    }

    public func picker(_ picker: PHPickerViewController, didFinishPicking results: [PHPickerResult]) {
        picker.dismiss(animated: true)
        guard let call = pickerCall else { return }
        pickerCall = nil
        if results.isEmpty { call.resolve(["items": []]); return }
        let folder = pickerFolder, root = pickerRoot, group = DispatchGroup(), lock = NSLock()
        var items: [[String: Any]] = [], errors: [String] = []
        var staged: [(index:Int,file:URL)] = []
        for (index,result) in results.enumerated() {
            let provider = result.itemProvider
            guard let type = provider.registeredTypeIdentifiers.first(where: { UTType($0)?.conforms(to: .image) == true }) else { continue }
            group.enter()
            provider.loadFileRepresentation(forTypeIdentifier: type) { location, error in
                defer { group.leave() }
                do {
                    guard let location else { throw error ?? WorkspaceFailure.invalid("Photo could not be imported.") }
                    // The provider's temporary URL is valid only during this
                    // callback. Finish the durable copy before returning.
                    if root == "device-drafts" {
                        let entry = try self.queue.sync { try self.workspace().importFile(location, folder: folder) }
                        lock.lock(); items.append(entry); lock.unlock()
                    } else {
                        let copied = try self.queue.sync { try self.stageImport(location) }
                        lock.lock(); staged.append((index,copied)); lock.unlock()
                    }
                } catch { lock.lock(); errors.append(error.localizedDescription); lock.unlock() }
            }
        }
        group.notify(queue: self.queue) {
            if root == "device-drafts" { call.resolve(["items":items,"errors":errors]) }
            else {
                guard let owner = try? self.mainWorkspace() else { call.reject("The Main workspace is unavailable. Imported bytes remain retained."); return }
                let capture = call.getBool("inbox") == true
                let pendingFiles = (capture ? staged.sorted(by:{ $0.index < $1.index }) : staged).map(\.file), existingErrors = errors
                if call.getBool("inbox") == true {
                    Task {
                        do {
                            let draft = try await owner.stageInbox(pendingFiles,taskSheet:call.getBool("taskSheet") == true)
                            if existingErrors.isEmpty { call.resolve(draft) }
                            else { call.reject(existingErrors.joined(separator:"\n")) }
                        } catch { call.reject(error.localizedDescription) }
                    }
                } else {
                    Task { await self.finishRemoteImport(owner,files:pendingFiles,root:root,folder:folder,call:call,errors:existingErrors) }
                }
            }
        }
    }

    private func stageImport(_ source: URL) throws -> URL {
        let info = try source.resourceValues(forKeys:[.isRegularFileKey,.isSymbolicLinkKey,.fileSizeKey])
        guard info.isRegularFile == true,info.isSymbolicLink != true,(info.fileSize ?? 0) <= 64 * 1024 * 1024,RemoteStore.validPath(source.lastPathComponent) else { throw WorkspaceFailure.invalid("Choose a regular attachment up to 64 MiB.") }
        let target = try workspace().base.appendingPathComponent("uploads/"+UUID().uuidString+"/"+source.lastPathComponent)
        try FileManager.default.createDirectory(at:target.deletingLastPathComponent(),withIntermediateDirectories:true)
        try FileManager.default.copyItem(at:source,to:target)
        let file = try FileHandle(forWritingTo:target); try file.synchronize(); try file.close()
        return target
    }
    private func finishRemoteImport(_ owner: MainWorkspace,files: [URL],root: String,folder: String,call: CAPPluginCall,errors initial: [String] = []) async {
        var items: [[String:Any]] = [], errors = initial
        for source in files {
            do {
                let value = try await owner.importFile(source,root:root,folder:folder)
                if value["source_state"] as? String == "accepted" { items.append(value) }
                else { errors.append("Attachment saved in Pending imports. Reconnect and insert its accepted file after upload; no broken link was added.") }
            } catch { errors.append(error.localizedDescription) }
        }
        call.resolve(["items":items,"errors":errors])
    }

    @objc public func share(_ call: CAPPluginCall) {
        queue.async {
            do {
                if let root = call.getString("root"),root != "device-drafts" {
                    let owner = try self.mainWorkspace(),path = call.getString("path") ?? ""
                    let pending = call.getString("pending_id")
                    Task {
                        do {
                            let source: URL
                            if let pending { source = try await owner.retainedCopy(pending,root:root) }
                            else { source = try await owner.shareURL(root:root,path:path) }
                            try await self.presentShare(source,call:call)
                        }
                        catch { call.reject(error.localizedDescription) }
                    }
                    return
                }
                let store = try self.workspace(), path = call.getString("path") ?? ""
                _ = try store.entry(path)
                let source = try store.url(path)
                try self.presentShare(source,call:call)
            } catch { call.reject(error.localizedDescription) }
        }
    }
    private func presentShare(_ source: URL,call: CAPPluginCall) throws {
                let directory = FileManager.default.temporaryDirectory.appendingPathComponent("LoomExports/" + UUID().uuidString)
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                let exported = directory.appendingPathComponent(source.lastPathComponent)
                try FileManager.default.copyItem(at: source, to: exported)
                DispatchQueue.main.async {
                    let picker = UIActivityViewController(activityItems: [exported], applicationActivities: nil)
                    if let popover = picker.popoverPresentationController, let view = self.bridge?.viewController?.view { popover.sourceView = view; popover.sourceRect = CGRect(x: view.bounds.midX, y: view.bounds.maxY - 60, width: 1, height: 1) }
                    picker.completionWithItemsHandler = { _, completed, _, _ in call.resolve(["completed": completed]) }
                    self.bridge?.viewController?.present(picker, animated: true)
                }
    }
}
