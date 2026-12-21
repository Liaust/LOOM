// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "LoomWorkspaceCore",
    platforms: [.iOS(.v16), .macOS(.v13)],
    products: [.library(name: "LoomWorkspaceCore", targets: ["LoomWorkspaceCore"])],
    targets: [
        .target(name: "LoomWorkspaceCore", path: "ios/App/App/Core", linkerSettings: [.linkedLibrary("sqlite3")]),
        .testTarget(name: "LoomWorkspaceCoreTests", dependencies: ["LoomWorkspaceCore"], path: "native-tests")
    ]
)
