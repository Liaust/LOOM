import UIKit
import UniformTypeIdentifiers

final class ShareViewController: UIViewController {
    private let status = UILabel()
    private let save = UIButton(type:.system)
    private let cancel = UIButton(type:.system)

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .systemBackground
        status.text = "Save to Loom Inbox"
        status.font = .preferredFont(forTextStyle:.headline)
        status.numberOfLines = 0
        save.setTitle("Save draft",for:.normal)
        save.addTarget(self,action:#selector(stage),for:.touchUpInside)
        cancel.setTitle("Cancel",for:.normal)
        cancel.addTarget(self,action:#selector(dismissShare),for:.touchUpInside)
        let stack = UIStackView(arrangedSubviews:[status,save,cancel])
        stack.axis = .vertical
        stack.spacing = 12
        stack.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.leadingAnchor.constraint(equalTo:view.layoutMarginsGuide.leadingAnchor),
            stack.trailingAnchor.constraint(equalTo:view.layoutMarginsGuide.trailingAnchor),
            stack.centerYAnchor.constraint(equalTo:view.centerYAnchor)
        ])
    }

    @objc private func dismissShare() {
        extensionContext?.cancelRequest(withError:CocoaError(.userCancelled))
    }

    @objc private func stage() {
        guard let root = InboxShare.location() else {
            status.text = "Inbox sharing is unavailable in this signed build."
            return
        }
        let providers = (extensionContext?.inputItems as? [NSExtensionItem] ?? []).flatMap { $0.attachments ?? [] }
        guard !providers.isEmpty,providers.count <= 16 else {
            status.text = "Share up to sixteen photos or PDFs, a link, or text."
            return
        }
        save.isEnabled = false
        cancel.isEnabled = false
        status.text = "Saving draft…"
        Task {
            var share = InboxShare()
            let staging = root.appendingPathComponent(".stage-"+share.id,isDirectory:true)
            do {
                try FileManager.default.createDirectory(at:staging,withIntermediateDirectories:true)
                for provider in providers {
                    if let id = provider.registeredTypeIdentifiers.first(where: { type in
                        guard let actual = UTType(type) else { return false }
                        return actual.conforms(to:.image) || actual.conforms(to:.pdf)
                    }) {
                        share.files.append(try await copy(provider,type:id,into:staging))
                    } else {
                        let value = try await sharedText(provider)
                        if !value.isEmpty { share.text += (share.text.isEmpty ? "" : "\n")+value }
                    }
                }
                try share.publish(staging:staging,into:root)
                extensionContext?.completeRequest(returningItems:nil)
            } catch {
                try? FileManager.default.removeItem(at:staging)
                status.text = "The share could not be saved. Reopen the original and try again."
                save.isEnabled = true
                cancel.isEnabled = true
            }
        }
    }

    private func copy(_ provider: NSItemProvider,type: String,into staging: URL) async throws -> InboxShare.Attachment {
        try await withCheckedThrowingContinuation { continuation in
            provider.loadFileRepresentation(forTypeIdentifier:type) { url,error in
                do {
                    guard let url else { throw error ?? CocoaError(.fileReadUnknown) }
                    continuation.resume(returning:try InboxShare.copy(url,to:staging))
                } catch { continuation.resume(throwing:error) }
            }
        }
    }

    private func sharedText(_ provider: NSItemProvider) async throws -> String {
        let type = provider.hasItemConformingToTypeIdentifier(UTType.url.identifier) ? UTType.url : .plainText
        return try await withCheckedThrowingContinuation { continuation in
            provider.loadItem(forTypeIdentifier:type.identifier,options:nil) { value,error in
                if let url = value as? URL,!url.isFileURL { continuation.resume(returning:url.absoluteString) }
                else if let text = value as? String { continuation.resume(returning:text) }
                else if let text = value as? NSAttributedString { continuation.resume(returning:text.string) }
                else { continuation.resume(throwing:error ?? CocoaError(.fileReadUnsupportedScheme)) }
            }
        }
    }
}
