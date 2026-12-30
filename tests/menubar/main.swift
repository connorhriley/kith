import Foundation

let args = CommandLine.arguments
if args.count > 1 {
    switch args[1] {
    case "--emit":
        // Both pipes exceed their buffers; a wait-before-read poll hangs here.
        FileHandle.standardError.write(Data(repeating: 120, count: 1048576))
        let object: [String: Any] = ["complete": true, "ownershipComplete": true, "coordination": ["available": true], "worktrees": [], "repos": [], "collisions": [], "recentEdits": [], "padding": String(repeating: "x", count: 1048576)]
        FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject: object))
    case "--partial": print("{\"complete\":false,\"repos\":[],\"collisions\":[],\"recentEdits\":[]}")
    case "--old-payload": print("{\"complete\":true,\"repos\":[],\"collisions\":[],\"recentEdits\":[]}")
    case "--invalid": print("not JSON")
    case "--failure": exit(1)
    case "--hang": Thread.sleep(forTimeInterval: 30)
    case "--lock":
        let owner = try RadarInstance(path: args[2])
        precondition(owner != nil)
        FileHandle.standardOutput.write(Data("1".utf8))
        withExtendedLifetime(owner) { Thread.sleep(forTimeInterval: 30) }
    default: exit(2)
    }
    exit(0)
}

let executable = URL(fileURLWithPath: args[0]).standardized.path
let good = try runRadar(executable: executable, arguments: ["--emit"])
precondition(good["complete"] as? Bool == true)
for mode in ["--partial", "--old-payload", "--invalid", "--failure", "--hang"] {
    var refused = false
    do { _ = try runRadar(executable: executable, arguments: [mode], timeout: 0.5) }
    catch { refused = true }
    precondition(refused, "must refuse \(mode)")
}
print("Native radar process checks passed: large stdout/stderr, invalid/partial output, nonzero exit and timeout.")

precondition(worktreeActivity("active") == "Active Kith lease")
precondition(worktreeActivity("retained").contains("inspect before cleanup"))
precondition(worktreeActivity("unregistered") == "No Kith session")
precondition(worktreeActivity("unknown") == "Ownership unavailable")
precondition(radarLabel("file\nname") == "file↵name")

// Verify AppleScript fallback passes untrusted strings strictly as argv (never interpolated into code).
let injectedTitle = "evil\\\" & do shell script \"id\""
let injectedBody = "repo\\\"\nend tell"
let notifArgs = notificationOsascriptArgs(title: injectedTitle, body: injectedBody)
precondition(notifArgs.contains("--"), "osascript notification must separate argv with --")
precondition(notifArgs.last == injectedTitle && notifArgs[notifArgs.count - 2] == injectedBody)
for i in 0..<(notifArgs.count - 2) {
    precondition(!notifArgs[i].contains("do shell script"), "untrusted title must never be interpolated into AppleScript source")
}
let termArgs = terminalOsascriptArgs(command: "cd '/tmp/a\\\"b' && kith status")
precondition(termArgs.contains("--") && termArgs.last == "cd '/tmp/a\\\"b' && kith status")
print("Native radar AppleScript argv isolation checks passed.")

// Verify daemon status adaptation + session derivation.
let adapted = adaptDaemonWorkspaceStatus([
    "enforcementMode": "warn",
    "repos": [[
        "checkoutRoot": "/tmp/demo-repo",
        "branch": "main",
        "workflowMode": "main",
        "dirtyCount": 2,
        "sessions": [[
            "id": "claude-1234",
            "client": "claude",
            "pid": 42,
            "branch": "main",
            "lastSeenAt": Int64(Date().timeIntervalSince1970 * 1000)
        ]],
        "locks": [[
            "id": "lk-1",
            "ownerSessionId": "claude-1234",
            "pattern": "src/app.ts"
        ]],
        "tasks": [[
            "id": "t-1",
            "title": "Fix auth",
            "status": "active",
            "ownerSessionId": "claude-1234"
        ]]
    ]]
], focusDir: "/tmp/demo-repo")
let coord = adapted["coordination"] as? [String: Any] ?? [:]
precondition(coord["enforcementMode"] as? String == "warn")
let derived = deriveRadarSessions(
    coordination: coord,
    worktrees: adapted["worktrees"] as? [[String: Any]] ?? [],
    collisions: adapted["collisions"] as? [[String: Any]] ?? [],
    recentEdits: adapted["recentEdits"] as? [[String: Any]] ?? [],
    watchDir: "/tmp/demo-repo"
)
precondition(derived.count == 1 && derived[0].agentId == "claude-1234" && derived[0].title.contains("Fix auth"))
print("Daemon adaptation and session derivation checks passed.")

var selection = RadarSelection()
selection.select("/tmp/project-a")
let old = selection.revision
selection.select("/tmp/project-b")
precondition(!selection.accepts(old), "An old scan must not relabel a new workspace")
let current = selection.revision
precondition(selection.accepts(current))
selection.select("/tmp/project-a")
precondition(!selection.accepts(old), "Returning to A must not accept its old scan")
print("Workspace selection rejects late completions, including A -> B -> A.")

let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
defer { try? FileManager.default.removeItem(at: folder) }
let lockPath = folder.appendingPathComponent("radar.lock").path
let holder = Process(), ready = Pipe()
holder.executableURL = URL(fileURLWithPath: executable)
holder.arguments = ["--lock", lockPath]; holder.standardOutput = ready
try holder.run()
precondition(ready.fileHandleForReading.readData(ofLength: 1) == Data("1".utf8))
let duplicate = try RadarInstance(path: lockPath)
precondition(duplicate == nil, "Repeat setup must not open another view")
kill(holder.processIdentifier, SIGKILL); holder.waitUntilExit()
let recovered = try RadarInstance(path: lockPath)
precondition(recovered != nil, "A crashed view must not leave a stale instance lock")
let link = folder.appendingPathComponent("redirect.lock").path
try FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: lockPath)
var redirected = false
do { _ = try RadarInstance(path: link) } catch { redirected = true }
precondition(redirected, "Redirected locks must be refused without altering their target")
withExtendedLifetime(recovered) {}
print("Radar instance checks passed: duplicate launch, crash recovery and symlink refusal.")
