import AppKit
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

// Verify daemon status adaptation + session derivation + module passthrough.
let adapted = adaptDaemonWorkspaceStatus([
    "enforcementMode": "warn",
    "activeModules": [["name": "fleet"]],
    "modules": [[
        "module": "fleet",
        "sectionTitle": "Fleet",
        "topItems": [[
            "id": "fleet-needs-1",
            "title": "Claude is asking you",
            "subtitle": "kith, main"
        ]]
    ]],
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
let activeMods = coord["activeModules"] as? [[String: Any]] ?? []
let modUIs = coord["modules"] as? [[String: Any]] ?? []
precondition(activeMods.count == 1 && activeMods[0]["name"] as? String == "fleet" && modUIs.count == 1 && (modUIs[0]["module"] as? String) == "fleet")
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

// Fleet notifications: only for agents that keep waiting, or finish after real work, and once each.
func fleetItem(_ state: String, ask: String = "") -> FleetHUDItem {
    var row: [String: Any] = ["id": "a", "state": state, "title": "Fix login"]
    if !ask.isEmpty {
        row["ask"] = ["id": ask, "kind": "question", "title": "?", "questions": [["question": "Q", "options": [["label": "Yes"]]]]]
    }
    return FleetHUDItem.read(row)!
}
var fleetWatch = FleetWatch()
let fleetStart = Date()
func fleetTell(_ state: String, _ at: Double, ask: String = "") -> [FleetWatch.Reason] {
    fleetWatch.update([fleetItem(state, ask: ask)], now: fleetStart.addingTimeInterval(at)).tell.map { $0.reason }
}
func check(_ ok: Bool, _ why: String) { precondition(ok, why) }
check(fleetTell("needs_input", 0, ask: "1").isEmpty, "What was waiting at launch is not news")
check(fleetTell("needs_input", 10, ask: "1").isEmpty, "Still not news")
check(fleetTell("working", 12).isEmpty, "Working is not news")
check(fleetTell("needs_input", 20, ask: "2").isEmpty, "Leave a moment to answer in Claude")
check(fleetTell("needs_input", 24, ask: "2") == [.waiting], "Then tell")
check(fleetTell("needs_input", 28, ask: "2").isEmpty, "Once is enough")
check(fleetTell("needs_input", 30, ask: "3").isEmpty, "A new prompt starts over")
check(fleetTell("needs_input", 34, ask: "3") == [.waiting], "A new prompt is news")
check(fleetWatch.update([fleetItem("working")], now: fleetStart.addingTimeInterval(36)).clear == ["a"], "An answered prompt withdraws its notification")
check(fleetTell("idle", 50).isEmpty, "Finished just now")
check(fleetTell("idle", 60).isEmpty, "Short work ends quietly")
check(fleetTell("working", 70).isEmpty, "Working again")
check(fleetTell("idle", 200).isEmpty, "Finished just now")
check(fleetTell("idle", 204) == [.finished], "Long work is worth telling")
check(fleetItem("needs_input", ask: "1").ask?.questions.first?.options.first?.label == "Yes", "Prompts are read from the snapshot")
let fleetFiles = FleetDiffFile.newestFirst(["a", "b", "c"].map { FleetDiffFile(path: $0) }, recent: ["b", "c"])
check(fleetFiles.map { $0.path } == ["c", "b", "a"], "Files it touched last come first")
let fleetNotes = [
    FleetNote(path: "b.go", line: 9, removed: true, code: "\treturn nil", text: "Why did this go?"),
    FleetNote(path: "a.go", line: 12, removed: false, code: "  total := 0", text: "Name it sum."),
]
check(FleetNote.message(fleetNotes, and: "Nearly there.") == "Nearly there.\n\nComments on your changes:\n\na.go:12\n> total := 0\nName it sum.\n\nb.go:9 (a line you removed, numbered as in the old file)\n> return nil\nWhy did this go?", "Comments name their file, line and side")
check(fleetNotes[0].id != FleetNote(path: "b.go", line: 9, removed: false, code: "", text: "").id, "Old and new line 9 are different lines")
let fleetRow = FleetHUDItem.read(["id": "r", "runId": "r", "runStatus": "ready_to_merge", "landing": ["summary": "main has moved on", "fix": "update"], "pr": ["url": "https://x/pull/3", "number": "3"]])!
let stuckRow = FleetHUDItem.read(["id": "r", "state": "blocked", "canRetry": true, "signIn": ["runner": "claude", "command": "claude auth login"]])!
precondition(stuckRow.canRetry && stuckRow.signIn == FleetSignIn(runner: "claude", command: "claude auth login"))
precondition(stuckRow != FleetHUDItem.read(["id": "r", "state": "working"])!, "a changed row must not equal the old one")
check(fleetRow.landing?.fix == "update" && fleetRow.landing?.clean == false && fleetRow.pr?.number == "3", "The outlook and pull request are read from the snapshot")
check(!fleetRow.canLand, "A task with an open pull request lands there")
func verdict(_ status: String, landing: [String: Any]? = nil, pr: [String: Any]? = nil) -> FleetVerdict? {
    var row: [String: Any] = ["id": "v", "runId": status.isEmpty ? "" : "v", "runStatus": status]
    row["landing"] = landing
    row["pr"] = pr
    return FleetVerdict.of(FleetHUDItem.read(row)!)
}
check(verdict("") == nil, "A session with changes isn't on its way anywhere")
check(verdict("ready_to_merge", landing: ["clean": true, "summary": "Lands cleanly on main"])?.tone == .ready, "Finished and clean is ready")
check(verdict("ready_to_merge", landing: ["kind": "moved", "target": "main", "files": ["a"]])?.title == "Conflicts with main", "Never ready while it conflicts")
check(verdict("ready_to_merge", landing: ["kind": "ahead"])?.tone == .caution, "Nor when a conflict is coming")
check(verdict("needs_review")?.tone == .caution, "Failed checks ask for a look")
check(verdict("ready_to_merge", pr: ["number": "3", "checks": "failing"])?.tone == .failed, "A pull request goes by its checks")
check(verdict("ready_to_merge", pr: ["number": "3", "checks": "failing", "summary": "build failed on pull request #3"])?.detail == "build", "The failing check is named, not cut off")
check(FleetVerdict.of(FleetHUDItem.read(["id": "v", "runId": "v", "runStatus": "merged", "subtitle": "Landed on main as abc1234"])!)?.detail == "On main as abc1234", "Landed is said once")
check(FleetFolder.fit("apps/web/src", width: 400) == "apps/web/src", "A folder that fits is shown whole")
check(FleetFolder.fit("apps/storefront/components/checkout", width: 80) == "…/checkout", "A long one loses whole folders from the front")
check(FleetFolder.fit("apps/checkout", width: 5) == "", "And never half a name")
check(verdict("ready_to_merge", landing: ["kind": "moved"], pr: ["number": "3", "checks": "passing"])?.tone == .caution, "Passing checks don't hide a conflict")
check(verdict("running")?.tone == .busy, "Running is not finished")
let fleetKinds = FleetDiffFile.parse("diff --git a/n b/n\nnew file mode 100644\n@@ -0,0 +1 @@\n+x\ndiff --git a/d b/d\ndeleted file mode 100644\n@@ -1 +0,0 @@\n-x\ndiff --git a/o b/r\nrename from o\nrename to r\ndiff --git a/e b/e\n@@ -1 +1 @@\n-new file mode\n+y")
check(fleetKinds.map { $0.change } == [.added, .deleted, .renamed, .edited], "The list says what happened to each file")
let fleetStore = FleetHUDStore()
fleetStore.items = [fleetRow]
fleetStore.selectItem("r")
fleetStore.setNote(fleetNotes[0])
fleetStore.setNote(fleetNotes[1])
var fleetEdited = fleetNotes[0]
fleetEdited.text = "Put it back."
fleetStore.setNote(fleetEdited)
check(fleetStore.selectedNotes.map { $0.text }.sorted() == ["Name it sum.", "Put it back."], "Editing a comment replaces it")
fleetEdited.text = ""
fleetStore.setNote(fleetEdited)
check(fleetStore.selectedNotes.count == 1, "An emptied comment is gone")
print("Fleet window checks passed: notifications, prompts, comments and file order.")

// Keyboard and VoiceOver.
check(spokenStatus(count: 2, warning: false, tooltip: "Kith: 2 active") == "2 active", "The icon says what its number means")
check(spokenStatus(count: 0, warning: true, tooltip: "") == "needs attention", "A warning is spoken")
_ = NSApplication.shared
let riskyAlert = destructiveAlert(title: "Remove worktree?", message: "", confirmLabel: "Remove")
riskyAlert.layout()
check(riskyAlert.buttons[0].keyEquivalent.isEmpty, "Return must not confirm something destructive")
check(riskyAlert.buttons[1].keyEquivalent == "\u{1b}", "Escape cancels")
let formAlert = NSAlert()
formAlert.addButton(withTitle: "Save")
formAlert.addButton(withTitle: "Cancel")
let formBox = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: 74))
let formScroll = NSScrollView(frame: formBox.bounds)
let formText = FormTextView(frame: NSRect(x: 0, y: 0, width: 316, height: 68))
formScroll.documentView = formText
formBox.addSubview(formScroll)
attachForm(formBox, typing: formText, to: formAlert)
for leave in [#selector(NSResponder.insertTab(_:)), #selector(NSResponder.insertBacktab(_:))] {
    check(formAlert.window.makeFirstResponder(formText), "The note can be typed in")
    formText.doCommand(by: leave)
    check(formText.string.isEmpty && formAlert.window.firstResponder !== formText, "Tab leaves the note field")
}
print("Menu bar accessibility checks passed: spoken status, safe alerts and Tab.")
