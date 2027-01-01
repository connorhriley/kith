import AppKit
import Carbon
import Foundation
import SwiftUI

// MARK: - Fleet HUD Models & Controller

struct FleetHUDItem: Identifiable, Hashable {
    let id: String
    let kind: String
    let client: String
    let title: String
    let subtitle: String
    let state: String
    let repoName: String
    let repoRoot: String
    let checkoutPath: String
    let branch: String
    let pid: Int
    let sessionId: String
    let runId: String
    let runStatus: String
    let logPath: String
    let lockedFiles: [String]
    let updatedAt: Int64
    var recentFiles: [String] = []
    var places: [String] = []
    var lastPrompt: String = ""
    var lastMessage: String = ""
    var sessionKey: String = ""
    var replyVia: String = "" // next_step | followup | paste, or empty when it can't take a reply
    var pendingReply: String = ""
    var replyDelivered: Bool = false
    var added: Int = 0
    var removed: Int = 0
    let wired: Bool
    let host: FleetHost
    var ask: FleetAsk? = nil
    var landing: FleetLanding? = nil
    var pr: FleetPullRequest? = nil
    var canOpenPR: Bool = false

    var canRetry: Bool = false
    var signIn: FleetSignIn? = nil

    // Equality covers every field: SwiftUI skips a row whose item is equal to the last one.
    func hash(into hasher: inout Hasher) { hasher.combine(id) }

    /// Stuck, asking, or ready to land.
    var isWaiting: Bool { ["blocked", "needs_input", "ready_to_merge"].contains(state) }

    /// Reads one row of Fleet's snapshot.
    static func read(_ row: [String: Any]) -> FleetHUDItem? {
        guard let id = row["id"] as? String else { return nil }
        func text(_ key: String) -> String { row[key] as? String ?? "" }
        return FleetHUDItem(
            id: id,
            kind: row["kind"] as? String ?? "session",
            client: row["client"] as? String ?? "agent",
            title: row["title"] as? String ?? "Agent",
            subtitle: text("subtitle"),
            state: row["state"] as? String ?? "working",
            repoName: text("repoName"),
            repoRoot: text("repoRoot"),
            checkoutPath: text("checkoutPath"),
            branch: text("branch"),
            pid: (row["pid"] as? NSNumber)?.intValue ?? 0,
            sessionId: text("sessionId"),
            runId: text("runId"),
            runStatus: text("runStatus"),
            logPath: text("logPath"),
            lockedFiles: row["lockedFiles"] as? [String] ?? [],
            updatedAt: (row["updatedAt"] as? NSNumber)?.int64Value ?? 0,
            recentFiles: row["recentFiles"] as? [String] ?? [],
            places: row["places"] as? [String] ?? [],
            lastPrompt: text("lastPrompt"),
            lastMessage: text("lastMessage"),
            sessionKey: text("sessionKey"),
            replyVia: text("replyVia"),
            pendingReply: text("pendingReply"),
            replyDelivered: row["replyDelivered"] as? Bool ?? false,
            added: row["added"] as? Int ?? 0,
            removed: row["removed"] as? Int ?? 0,
            wired: row["wired"] as? Bool ?? true,
            host: FleetHost(fields: row["host"] as? [String: Any] ?? [:]),
            ask: (row["ask"] as? [String: Any]).flatMap(FleetAsk.init(row:)),
            landing: (row["landing"] as? [String: Any]).map(FleetLanding.init(row:)),
            pr: (row["pr"] as? [String: Any]).map(FleetPullRequest.init(row:)),
            canOpenPR: row["canOpenPR"] as? Bool ?? false,
            canRetry: row["canRetry"] as? Bool ?? false,
            signIn: (row["signIn"] as? [String: Any]).flatMap(FleetSignIn.init(row:))
        )
    }

    var canLand: Bool {
        !runId.isEmpty && pr == nil && (runStatus == "ready_to_merge" || runStatus == "needs_review")
            && subtitle != "Finished without changing any files"
            && landing?.kind != "moved" && landing?.kind != "local"
    }

    var isActiveRun: Bool {
        !runId.isEmpty && (runStatus == "running" || runStatus == "queued")
    }

    var clientName: String {
        switch client {
        case "opencode": return "OpenCode"
        case "cmd": return "The command"
        case "": return "The agent"
        default: return client.prefix(1).uppercased() + client.dropFirst()
        }
    }

    /// Where it is working: every repo it touches, plus the branch when that says something.
    var where_: String {
        var text = places.count > 1 ? places.joined(separator: ", ") : repoName
        if places.count < 2, !branch.isEmpty, branch != "main", branch != "master" { text += " on \(branch)" }
        return text
    }

    var relativeAge: String {
        guard updatedAt > 0 else { return "" }
        let sec = max(1, Int(Date().timeIntervalSince1970) - Int(updatedAt / 1000))
        if sec < 60 { return "now" }
        if sec < 3600 { return "\(sec / 60)m" }
        return "\(sec / 3600)h"
    }
}

/// Where an agent runs, as Fleet reported it.
struct FleetHost: Equatable {
    var fields: [String: Any] = [:]
    static func == (a: FleetHost, b: FleetHost) -> Bool { NSDictionary(dictionary: a.fields).isEqual(to: b.fields) }
}

/// An agent whose command is signed out, and the command that signs it in.
struct FleetSignIn: Equatable {
    var runner: String
    var command: String

    init(runner: String, command: String) { (self.runner, self.command) = (runner, command) }
    init?(row: [String: Any]) {
        guard let runner = row["runner"] as? String, let command = row["command"] as? String else { return nil }
        self.init(runner: runner, command: command)
    }
}

/// What would happen if this agent's work landed now.
struct FleetLanding: Equatable {
    var clean = false
    var kind = "" // moved | local | ahead
    var target = ""
    var files: [String] = [] // where it conflicts
    var summary = ""
    var fix = "" // update | tell, or empty when only you can do something about it
    var tell = ""

    init(clean: Bool = false, kind: String = "", files: [String] = [], summary: String, fix: String = "", tell: String = "", target: String = "main") {
        (self.clean, self.kind, self.files, self.summary, self.fix, self.tell, self.target) = (clean, kind, files, summary, fix, tell, target)
    }

    /// The summary without what the bar above it already says.
    var reason: String {
        let said = "Can't land yet: "
        guard summary.hasPrefix(said) else { return summary }
        let rest = summary.dropFirst(said.count)
        return rest.prefix(1).uppercased() + rest.dropFirst()
    }

    init(row: [String: Any]) {
        clean = row["clean"] as? Bool ?? false
        kind = row["kind"] as? String ?? ""
        target = row["target"] as? String ?? ""
        files = row["files"] as? [String] ?? []
        summary = row["summary"] as? String ?? ""
        fix = row["fix"] as? String ?? ""
        tell = row["tell"] as? String ?? ""
    }
}

/// Where a piece of work stands, in a few words.
struct FleetVerdict: Equatable {
    enum Tone { case ready, caution, failed, busy, done }
    let tone: Tone
    let title: String
    var detail = ""

    /// Nil for a session that isn't on its way anywhere, which just has changes.
    static func of(_ item: FleetHUDItem) -> FleetVerdict? {
        if item.isActiveRun { return FleetVerdict(tone: .busy, title: "Still working", detail: item.subtitle) }
        if item.runStatus == "merged" { return FleetVerdict(tone: .done, title: "Landed", detail: item.subtitle.hasPrefix("Landed on ") ? "On " + item.subtitle.dropFirst(10) : item.subtitle) }
        if let landing = item.landing, !landing.clean {
            switch landing.kind {
            case "moved": return FleetVerdict(tone: .caution, title: "Conflicts with \(landing.target.isEmpty ? "the base branch" : landing.target)")
            case "local": return FleetVerdict(tone: .caution, title: "Can't land yet")
            default: return FleetVerdict(tone: .caution, title: "Will conflict")
            }
        }
        if let pr = item.pr {
            switch pr.checks {
            case "passing": return FleetVerdict(tone: .ready, title: "Checks passed", detail: "Pull request #\(pr.number)")
            case "failing": return FleetVerdict(tone: .failed, title: "Checks failed", detail: pr.summary.replacingOccurrences(of: " failed on pull request #\(pr.number)", with: "")) // The title and the button say the rest.
            case "running": return FleetVerdict(tone: .busy, title: "Checks running", detail: "Pull request #\(pr.number)")
            default: return FleetVerdict(tone: .done, title: "Pull request open", detail: pr.summary)
            }
        }
        switch item.runStatus {
        case "ready_to_merge": return FleetVerdict(tone: .ready, title: "Ready to land", detail: item.landing?.summary ?? item.subtitle)
        case "needs_review": return FleetVerdict(tone: .caution, title: "Look this over first", detail: item.subtitle)
        default: return nil
        }
    }
}

struct FleetPullRequest: Equatable {
    var url = ""
    var number = ""
    var checks = "" // passing | failing | running
    var summary = ""
    var behind = false

    init(url: String, number: String, checks: String, summary: String, behind: Bool = false) {
        (self.url, self.number, self.checks, self.summary, self.behind) = (url, number, checks, summary, behind)
    }

    init(row: [String: Any]) {
        url = row["url"] as? String ?? ""
        number = row["number"] as? String ?? ""
        checks = row["checks"] as? String ?? ""
        summary = row["summary"] as? String ?? ""
        behind = row["behind"] as? Bool ?? false
    }
}

/// A comment on one line of a diff, waiting to be sent.
struct FleetNote: Identifiable, Equatable {
    var id: String { "\(path):\(removed ? "-" : "+")\(line)" }
    let path: String
    let line: Int
    let removed: Bool // the line number is the old file's
    let code: String
    var text: String

    /// What the agent reads.
    static func message(_ notes: [FleetNote], and more: String) -> String {
        let sorted = notes.sorted { ($0.path, $0.line) < ($1.path, $1.line) }
        var parts = more.isEmpty ? [] : [more]
        parts.append(sorted.count == 1 ? "A comment on your changes:" : "Comments on your changes:")
        for note in sorted {
            let place = "\(note.path):\(note.line)" + (note.removed ? " (a line you removed, numbered as in the old file)" : "")
            let code = note.code.trimmingCharacters(in: .whitespaces)
            parts.append(place + (code.isEmpty ? "" : "\n> \(code.prefix(200))") + "\n\(note.text)")
        }
        return parts.joined(separator: "\n\n")
    }
}

/// A prompt an agent is showing, which can be answered from here.
struct FleetAsk: Equatable {
    struct Option: Equatable {
        let label: String
        var detail: String = ""
    }

    struct Question: Equatable {
        let text: String
        var header: String = ""
        var multi: Bool = false
        let options: [Option]
    }

    let id: String
    let kind: String // question | plan | permission
    let title: String
    var detail: String = ""
    var reason: String = ""
    var always: String = "" // the rule that "always allow" saves
    var questions: [Question] = []

    init(id: String, kind: String, title: String, detail: String = "", reason: String = "", always: String = "", questions: [Question] = []) {
        (self.id, self.kind, self.title, self.detail, self.reason, self.always, self.questions) = (id, kind, title, detail, reason, always, questions)
    }

    init?(row: [String: Any]) {
        guard let id = row["id"] as? String, let kind = row["kind"] as? String else { return nil }
        self.init(
            id: id,
            kind: kind,
            title: row["title"] as? String ?? "",
            detail: row["detail"] as? String ?? "",
            reason: row["reason"] as? String ?? "",
            always: row["always"] as? String ?? "",
            questions: (row["questions"] as? [[String: Any]] ?? []).map { q in
                Question(
                    text: q["question"] as? String ?? "",
                    header: q["header"] as? String ?? "",
                    multi: q["multiSelect"] as? Bool ?? false,
                    options: (q["options"] as? [[String: Any]] ?? []).map {
                        Option(label: $0["label"] as? String ?? "", detail: $0["description"] as? String ?? "")
                    }
                )
            }
        )
    }
}

/// One step of an agent's session: something you said, something it said, or what it did in between.
struct FleetStep: Identifiable, Equatable {
    let id: Int
    let who: String // you | agent | did
    var text: String = ""
    var steps: [String] = []
}

struct FleetHUDRepo: Identifiable, Hashable {
    var id: String { root }
    let name: String
    let root: String
    let branch: String
}

/// What Fleet knows about a task before it starts.
struct FleetPlan: Equatable {
    struct Place: Equatable, Identifiable {
        var id: String { glob }
        let name: String
        let glob: String
        let changes: Int
        let who: String
    }

    var branch = ""
    var runner = ""
    var check = ""
    var checks: [String] = []
    var places: [Place] = []
    var wait = ""
    var signedOut: [FleetSignIn] = []
    var leftOut = "" // says which work the task won't see

    static func read(_ row: [String: Any]) -> FleetPlan {
        FleetPlan(
            branch: row["branch"] as? String ?? "",
            runner: row["runner"] as? String ?? "",
            check: row["check"] as? String ?? "",
            checks: row["checks"] as? [String] ?? [],
            places: (row["places"] as? [[String: Any]] ?? []).compactMap { r in
                guard let name = r["name"] as? String, let glob = r["glob"] as? String else { return nil }
                return Place(name: name, glob: glob, changes: (r["changes"] as? NSNumber)?.intValue ?? 0, who: r["who"] as? String ?? "")
            },
            wait: row["wait"] as? String ?? "",
            signedOut: (row["signedOut"] as? [[String: Any]] ?? []).compactMap(FleetSignIn.init(row:)),
            leftOut: row["leftOut"] as? String ?? ""
        )
    }
}

struct FleetHUDCounts {
    var blocked: Int = 0
    var needsInput: Int = 0
    var readyToMerge: Int = 0
    var working: Int = 0
    var idle: Int = 0
    var discovered: Int = 0
}

final class FleetHUDStore: ObservableObject {
    @Published var items: [FleetHUDItem] = []
    @Published var repos: [FleetHUDRepo] = []
    @Published var counts = FleetHUDCounts()
    @Published var selectedId: String? = nil
    @Published var headline: String = ""
    @Published var diffFiles: [FleetDiffFile] = []
    @Published var openFiles: Set<String> = []
    @Published var runners: [(name: String, label: String)] = []
    @Published var loaded = false
    @Published var offline = false
    @Published var logText: String = ""
    @Published var history: [FleetStep] = []
    @Published var picks: [String: [String]] = [:] // chosen options, by question
    private var askShown: (id: String, at: Date) = ("", .distantPast)
    @Published var statusLine: String = "" {
        didSet { if !statusLine.isEmpty { statusUntil = Date().addingTimeInterval(8) } }
    }
    private var statusUntil = Date.distantPast // A refresh must not wipe a message before it is read.
    @Published var detailFor = "" // whose changes have arrived
    @Published var actionBusy: Bool = false
    @Published var showDispatchForm: Bool = false

    // Dispatch form fields
    @Published var dispatchRepo: String = ""
    @Published var dispatchRunner: String = "claude"
    @Published var dispatchPrompt: String = ""
    @Published var dispatchScope: String = "" // typed paths, besides the chosen places
    @Published var dispatchPlaces: Set<String> = []
    @Published var dispatchVerify: String = ""
    @Published var plan: FleetPlan?
    @Published var signingIn: Set<String> = [] // agents whose sign-in was opened from here
    @Published var planProblem = "" // why a task can't start here
    private var plannedRepo = ""
    private var startedRun = "" // selected once it shows up in the list
    @Published var dispatchStrategy: String = "squash"
    @Published var dispatchBusy: Bool = false

    var socketPath: String = defaultDaemonSocketPath()
    var defaultWorkspace: String = ""
    private var triedAutostartFleet = false
    private var missed = 0

    var selectedItem: FleetHUDItem? {
        items.first { $0.id == selectedId } ?? items.first
    }

    func refresh() {
        let sock = socketPath
        let ws = defaultWorkspace
        DispatchQueue.global(qos: .userInitiated).async {
            var reply = callModuleActionRPC(
                socketPath: sock,
                module: "fleet",
                action: "snapshot",
                payload: ["focusDir": ws],
                timeoutSec: 5
            )
            // If kith-fleet sidecar is installed but not yet running, start it cleanly once.
            if (reply == nil || reply?["ok"] as? Bool != true), !self.triedAutostartFleet {
                self.triedAutostartFleet = true
                if self.trySpawnFleetSidecar(coreSocket: sock) {
                    Thread.sleep(forTimeInterval: 0.45)
                    reply = callModuleActionRPC(
                        socketPath: sock,
                        module: "fleet",
                        action: "snapshot",
                        payload: ["focusDir": ws],
                        timeoutSec: 5
                    )
                }
            }
            DispatchQueue.main.async {
                guard let reply = reply, reply["ok"] as? Bool == true,
                      let data = reply["data"] as? [String: Any],
                      let snap = data["snapshot"] as? [String: Any] else {
                    self.missed += 1
                    if self.missed > 1 || !self.loaded { // One slow answer, or a restart, is not an outage.
                        self.offline = true
                        self.items = []
                        self.headline = "Fleet isn't running"
                    }
                    return
                }
                self.missed = 0
                self.offline = false
                self.loaded = true
                if !self.actionBusy, Date() > self.statusUntil {
                    self.statusLine = ""
                }
                let rawAtt = snap["attention"] as? [[String: Any]] ?? []
                let parsedItems = rawAtt.compactMap(FleetHUDItem.read)
                let rawRepos = snap["repos"] as? [[String: Any]] ?? []
                let parsedRepos: [FleetHUDRepo] = rawRepos.compactMap { r in
                    guard let root = r["root"] as? String, !root.isEmpty else { return nil }
                    return FleetHUDRepo(
                        name: r["name"] as? String ?? URL(fileURLWithPath: root).lastPathComponent,
                        root: root,
                        branch: r["branch"] as? String ?? "main"
                    )
                }
                let rawCounts = snap["counts"] as? [String: Any] ?? [:]
                self.counts = FleetHUDCounts(
                    blocked: (rawCounts["blocked"] as? NSNumber)?.intValue ?? 0,
                    needsInput: (rawCounts["needsInput"] as? NSNumber)?.intValue ?? 0,
                    readyToMerge: (rawCounts["readyToMerge"] as? NSNumber)?.intValue ?? 0,
                    working: (rawCounts["working"] as? NSNumber)?.intValue ?? 0,
                    idle: (rawCounts["idle"] as? NSNumber)?.intValue ?? 0,
                    discovered: (rawCounts["discovered"] as? NSNumber)?.intValue ?? 0
                )
                self.headline = snap["headline"] as? String ?? ""
                let found = (data["runners"] as? [[String: Any]] ?? []).compactMap { r -> (name: String, label: String)? in
                    guard r["available"] as? Bool == true, let name = r["name"] as? String, name != "cmd" else { return nil }
                    return (name, r["label"] as? String ?? name)
                }
                self.runners = found
                if let first = found.first, !found.contains(where: { $0.name == self.dispatchRunner }) { self.dispatchRunner = first.name }
                self.items = parsedItems
                self.repos = parsedRepos
                if let mine = parsedItems.first(where: { !self.startedRun.isEmpty && $0.runId == self.startedRun }) {
                    self.startedRun = ""
                    self.selectItem(mine.id)
                }
                if self.showDispatchForm { self.loadPlan() }
                if self.dispatchRepo.isEmpty, let first = parsedRepos.first {
                    self.dispatchRepo = first.root
                }
                if self.selectedId == nil || !parsedItems.contains(where: { $0.id == self.selectedId }) {
                    self.selectedId = parsedItems.first?.id
                }
                self.noteAsk()
                self.loadSelectedDetail()
            }
        }
    }

    private func trySpawnFleetSidecar(coreSocket: String) -> Bool {
        let fm = FileManager.default
        let home = NSHomeDirectory()
        let exeDir = URL(fileURLWithPath: CommandLine.arguments[0]).deletingLastPathComponent().path
        let candidates = [
            (home as NSString).appendingPathComponent(".local/share/kith/modules/kith-fleet"),
            (home as NSString).appendingPathComponent(".local/share/kith/bin/kith-fleet"),
            "/opt/homebrew/bin/kith-fleet",
            "/usr/local/bin/kith-fleet",
            (exeDir as NSString).appendingPathComponent("kith-fleet")
        ]
        guard let fleetBin = candidates.first(where: { fm.isExecutableFile(atPath: $0) }) else {
            return false
        }
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: fleetBin)
        proc.arguments = ["daemon", "--socket", coreSocket]
        proc.standardInput = FileHandle.nullDevice
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice
        do {
            try proc.run()
            return true
        } catch {
            return false
        }
    }

    func selectItem(_ id: String?) {
        guard selectedId != id else { return }
        selectedId = id
        diffFiles = []
        openFiles = []
        logText = ""
        history = []
        noteAsk()
        loadSelectedDetail()
    }

    @Published var filter: String = ""

    static let waitingGroup = "waiting"

    /// Agents that wait on you come first, whatever their repository. The rest are grouped by repository.
    var groups: [(name: String, root: String, items: [FleetHUDItem])] {
        let want = filter.trimmingCharacters(in: .whitespaces).lowercased()
        var out: [(name: String, root: String, items: [FleetHUDItem])] = []
        for item in items {
            let text = [item.title, item.repoName, item.branch, item.clientName, item.subtitle].joined(separator: " ").lowercased()
            guard want.isEmpty || text.contains(want) else { continue }
            if item.isWaiting {
                if out.first?.root != Self.waitingGroup { out.insert(("Waiting for you", Self.waitingGroup, []), at: 0) }
                out[0].items.append(item)
            } else if let at = out.firstIndex(where: { $0.name == item.repoName && $0.root == item.repoRoot }) {
                out[at].items.append(item)
            } else {
                out.append((item.repoName, item.repoRoot, [item]))
            }
        }
        return out
    }

    func moveSelection(_ step: Int) {
        let shown = groups.flatMap(\.items)
        guard !shown.isEmpty else { return }
        let at = shown.firstIndex { $0.id == selectedItem?.id } ?? 0
        selectItem(shown[min(max(at + step, 0), shown.count - 1)].id)
    }

    /// Goes to the next agent that is stuck, asking, or ready to land.
    func selectNextWaiting() {
        let waiting = items.filter(\.isWaiting)
        guard !waiting.isEmpty else {
            statusLine = "Nothing is waiting for you."
            return
        }
        let at = waiting.firstIndex { $0.id == selectedItem?.id } ?? -1
        selectItem(waiting[(at + 1) % waiting.count].id)
    }

    func loadSelectedDetail() {
        guard let item = selectedItem else {
            diffFiles = []
            logText = ""
            return
        }
        let sock = socketPath
        DispatchQueue.global(qos: .userInitiated).async {
            var ask: [String: Any] = ["checkoutPath": item.checkoutPath, "baseBranch": ""]
            // A run owns its worktree. Other agents share a checkout, so ask only for the files they edited.
            if item.runId.isEmpty { ask["paths"] = item.recentFiles }
            let diffResp = callModuleActionRPC(socketPath: sock, module: "fleet", action: "diff", payload: ask, timeoutSec: 4)
            let files = FleetDiffFile.newestFirst(
                FleetDiffFile.parse((diffResp?["data"] as? [String: Any])?["diff"] as? String ?? ""), recent: item.recentFiles
            )
            var steps: [FleetStep] = []
            if !item.runId.isEmpty {
                let resp = callModuleActionRPC(socketPath: sock, module: "fleet", action: "history", payload: ["runId": item.runId], timeoutSec: 4)
                steps = FleetStep.read((resp?["data"] as? [String: Any])?["history"] as? [[String: Any]] ?? [])
            } else if !item.sessionKey.isEmpty {
                let resp = callModuleActionRPC(
                    socketPath: sock, module: "fleet", action: "history",
                    payload: ["sessionKey": item.sessionKey, "cwd": item.host.fields["cwd"] as? String ?? item.checkoutPath], timeoutSec: 4
                )
                steps = FleetStep.read((resp?["data"] as? [String: Any])?["history"] as? [[String: Any]] ?? [])
            }
            var log = ""
            if !item.runId.isEmpty || !item.logPath.isEmpty {
                let logResp = callModuleActionRPC(
                    socketPath: sock, module: "fleet", action: "log.tail",
                    payload: ["runId": item.runId, "logPath": item.logPath], timeoutSec: 4
                )
                log = (logResp?["data"] as? [String: Any])?["log"] as? String ?? ""
            }
            DispatchQueue.main.async {
                guard self.selectedItem?.id == item.id else { return } // The selection moved on.
                if self.detailFor != item.id { self.detailFor = item.id }
                if self.diffFiles != files {
                    if self.diffFiles.isEmpty { self.openFiles = FleetDiffFile.openAtFirst(files) }
                    self.diffFiles = files
                }
                if self.history != steps { self.history = steps }
                if self.logText != log { self.logText = log }
            }
        }
    }

    @Published var drafts: [String: String] = [:]
    @Published var notes: [String: [FleetNote]] = [:] // comments on the diff, by agent

    var selectedNotes: [FleetNote] { notes[selectedItem?.id ?? ""] ?? [] }

    /// A comment can be written whenever there is a way to send it. While a prompt is open, sending waits.
    var canComment: Bool { !(selectedItem?.replyVia ?? "").isEmpty }

    func setNote(_ note: FleetNote) {
        guard let id = selectedItem?.id else { return }
        var mine = notes[id, default: []].filter { $0.id != note.id }
        if !note.text.isEmpty { mine.append(note) }
        notes[id] = mine.isEmpty ? nil : mine
    }

    var draft: String {
        get { drafts[selectedItem?.id ?? ""] ?? "" }
        set { drafts[selectedItem?.id ?? ""] = newValue }
    }

    /// Sends the draft by the route Fleet reported for this agent. The draft is kept if anything fails.
    func sendReply() {
        guard let item = selectedItem, !actionBusy else { return }
        var text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let comments = item.replyVia == "answer" ? [] : selectedNotes
        guard !text.isEmpty || !comments.isEmpty else { return }
        if !comments.isEmpty { text = FleetNote.message(comments, and: text) }
        let sent = { [weak self] in
            guard let self = self else { return }
            let left = self.notes[item.id, default: []].filter { !comments.contains($0) } // You may have added one meanwhile.
            self.notes[item.id] = left.isEmpty ? nil : left
        }
        switch item.replyVia {
        case "answer":
            guard let ask = item.ask else { return }
            if ask.kind != "question" {
                answer(["allow": false, "message": text], done: "Told it no, and why.")
            } else if let open = ask.questions.first(where: { picks[$0.text, default: []].isEmpty }) ?? ask.questions.first {
                picks[open.text] = [text]
                draft = ""
                if askComplete { sendPicks() }
            }
        case "next_step", "wake":
            let done = item.replyVia == "wake" ? "Sent. It's on it." : "Sent. It'll read this at its next step."
            deliver("session.message", ["sessionKey": item.sessionKey, "text": text], for: item, done: done, core: true, then: sent)
        case "followup":
            deliver("run.followup", ["runId": item.runId, "text": text], for: item, done: "Sent. It's picking the work back up.", then: sent)
        default:
            copyAndOpen(text, item)
        }
    }

    // MARK: Answering a prompt

    /// Notes when the prompt on screen changes, so a click meant for the last one can't answer the next.
    private func noteAsk() {
        let id = selectedItem?.ask?.id ?? ""
        guard id != askShown.id else { return }
        askShown = (id, Date())
        picks = [:]
    }

    var askComplete: Bool {
        selectedItem?.ask?.questions.allSatisfy { !picks[$0.text, default: []].isEmpty } ?? false
    }

    /// One question with one choice is answered at once. Otherwise choices collect until you send them.
    func pick(_ option: String, for question: FleetAsk.Question) {
        guard let ask = selectedItem?.ask else { return }
        if question.multi {
            var chosen = picks[question.text] ?? []
            if let at = chosen.firstIndex(of: option) { chosen.remove(at: at) } else { chosen.append(option) }
            picks[question.text] = chosen
        } else {
            picks[question.text] = [option]
            if ask.questions.count == 1 { sendPicks() }
        }
    }

    func sendPicks() {
        guard askComplete else { return }
        let answers = picks.mapValues { $0.joined(separator: ", ") }
        answer(["allow": true, "answers": answers], done: answers.count == 1 ? "Answered: \(answers.first!.value)" : "Sent your answers.")
    }

    /// This goes straight to kithd, which checks that the request comes from Kith's own app.
    func answer(_ decision: [String: Any], done: String) {
        guard let item = selectedItem, let ask = item.ask, !actionBusy,
              askShown.id == ask.id, Date().timeIntervalSince(askShown.at) > 0.5 else { return }
        var payload = decision
        payload["id"] = ask.id
        deliver("session.answer", payload, for: item, done: done, core: true)
    }

    func copyPath(_ path: String) {
        NSPasteboard.general.clearContents()
        statusLine = NSPasteboard.general.setString(path, forType: .string) ? "Copied \(path)" : "Couldn't copy the path."
    }

    func withdrawReply() {
        guard let item = selectedItem else { return }
        drafts[item.id] = item.pendingReply
        let text = item.pendingReply
        deliver("session.message", ["sessionKey": item.sessionKey, "text": ""], for: item, done: "Not sent yet. Edit it and send again.", keep: text, core: true)
    }

    /// For a reply that was queued but the agent finished first.
    func pasteQueuedReply() {
        guard let item = selectedItem else { return }
        deliver("session.message", ["sessionKey": item.sessionKey, "text": ""], for: item, done: "", core: true) {
            self.copyAndOpen(item.pendingReply, item)
        }
    }

    private func copyAndOpen(_ text: String, _ item: FleetHUDItem) {
        NSPasteboard.general.clearContents()
        guard NSPasteboard.general.setString(text, forType: .string) else {
            statusLine = "Couldn't copy the reply."
            return
        }
        jumpSelected(note: "Your reply is on the clipboard. ⌘V and it's in.")
    }

    private func deliver(_ action: String, _ payload: [String: Any], for item: FleetHUDItem, done: String, keep: String = "", core: Bool = false, then: (() -> Void)? = nil) {
        actionBusy = true
        let sock = socketPath
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = core
                ? callDaemonRPC(socketPath: sock, method: action, params: payload, timeoutSec: 6)
                : callModuleActionRPC(socketPath: sock, module: "fleet", action: action, payload: payload, timeoutSec: 6)
            DispatchQueue.main.async {
                self.actionBusy = false
                guard resp?["ok"] as? Bool == true else {
                    self.statusLine = "That didn't send: \(resp?["error"] as? String ?? "no answer from Fleet")"
                    return
                }
                self.drafts[item.id] = keep
                self.statusLine = done
                self.refresh()
                then?()
            }
        }
    }

    func jumpSelected(note: String = "") {
        guard let item = selectedItem else { return }
        let sock = socketPath
        let target: [String: Any] = ["target": item.host.fields, "client": item.client, "sessionKey": item.sessionKey]
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = callModuleActionRPC(
                socketPath: sock,
                module: "fleet",
                action: "jump",
                payload: target,
                timeoutSec: 4
            )
            DispatchQueue.main.async {
                if let resp = resp, resp["ok"] as? Bool == true {
                    self.statusLine = note.isEmpty ? (resp["message"] as? String ?? "") : note
                } else {
                    let why = resp?["error"] as? String ?? "Couldn't open its window."
                    self.statusLine = note.isEmpty ? why : note + " " + why
                }
            }
        }
    }

    /// Does what the outlook offers: has Kith and the agent merge the target in, or tells the agent about it.
    func fixLanding() {
        guard let item = selectedItem, let landing = item.landing, !actionBusy else { return }
        if landing.fix == "update" {
            deliver("run.update", ["runId": item.runId], for: item, done: "\(item.clientName) is sorting out the conflict.", keep: draft)
        } else if !landing.tell.isEmpty {
            // Yours to read and change before it goes.
            draft = draft.isEmpty ? landing.tell : draft + "\n\n" + landing.tell
        }
    }

    /// Opens the agent's own sign-in in Terminal. Kith never sees what you type there.
    func startSignIn(_ signIn: FleetSignIn) {
        DispatchQueue.global(qos: .userInitiated).async {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
            proc.arguments = terminalOsascriptArgs(command: signIn.command)
            proc.standardError = FileHandle.nullDevice
            proc.standardOutput = FileHandle.nullDevice
            let opened = (try? proc.run()) != nil
            if opened { proc.waitUntilExit() }
            DispatchQueue.main.async {
                if opened && proc.terminationStatus == 0 {
                    self.signingIn.insert(signIn.runner)
                    self.statusLine = "Finish signing in in Terminal, then come back here."
                } else {
                    self.statusLine = "Couldn't open Terminal. Run this yourself: \(signIn.command)"
                }
            }
        }
    }

    func retrySelected() {
        guard let item = selectedItem, item.canRetry, !actionBusy else { return }
        deliver("run.retry", ["runId": item.runId], for: item, done: "", keep: draft)
    }

    func openPullRequest() {
        guard let item = selectedItem, !actionBusy else { return }
        let sock = socketPath
        actionBusy = true
        statusLine = item.pr == nil ? "Opening a pull request…" : "Pushing the latest…"
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = callModuleActionRPC(socketPath: sock, module: "fleet", action: "run.pr", payload: ["runId": item.runId], timeoutSec: 240)
            DispatchQueue.main.async {
                self.actionBusy = false
                if resp?["ok"] as? Bool == true {
                    self.statusLine = item.pr == nil ? "Your pull request is open." : "The pull request has the latest."
                    self.refresh()
                } else {
                    self.statusLine = "No pull request: \(resp?["error"] as? String ?? "no answer from Fleet")"
                }
            }
        }
    }

    func landSelected() {
        guard let item = selectedItem, item.canLand else { return }
        let sock = socketPath
        let runId = item.runId
        actionBusy = true
        statusLine = "One last check, then it lands…"
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = callModuleActionRPC(
                socketPath: sock,
                module: "fleet",
                action: "run.land",
                payload: ["runId": runId, "strategy": "squash", "cleanup": true],
                timeoutSec: 360
            )
            DispatchQueue.main.async {
                self.actionBusy = false
                if let resp = resp, resp["ok"] as? Bool == true {
                    let branch = (resp["data"] as? [String: Any])?["targetBranch"] as? String ?? ""
                    self.statusLine = branch.isEmpty ? "Landed." : "Landed on \(branch)."
                    self.refresh()
                } else {
                    self.statusLine = "Couldn't land it: \(resp?["error"] as? String ?? "no answer from Fleet")"
                }
            }
        }
    }

    func cancelOrDiscardSelected() {
        guard let item = selectedItem else { return }
        let sock = socketPath
        actionBusy = true
        if !item.runId.isEmpty {
            let action = item.isActiveRun ? "run.cancel" : "run.discard"
            let runId = item.runId
            statusLine = item.isActiveRun ? "Stopping it…" : "Throwing it away…"
            DispatchQueue.global(qos: .userInitiated).async {
                let resp = callModuleActionRPC(
                    socketPath: sock,
                    module: "fleet",
                    action: action,
                    payload: ["runId": runId],
                    timeoutSec: 10
                )
                DispatchQueue.main.async {
                    self.actionBusy = false
                    if let resp = resp, resp["ok"] as? Bool == true {
                        self.statusLine = resp["message"] as? String ?? "Updated \(runId)."
                        self.refresh()
                    } else {
                        self.statusLine = "That didn't work: \(resp?["error"] as? String ?? "unknown error")"
                    }
                }
            }
        } else if !item.sessionId.isEmpty {
            let sid = item.sessionId
            let repoRoot = item.repoRoot
            statusLine = "Freeing its files…"
            DispatchQueue.global(qos: .userInitiated).async {
                let resp = callModuleActionRPC(
                    socketPath: sock,
                    module: "fleet",
                    action: "session.clear",
                    payload: ["repoDir": repoRoot, "target": sid],
                    timeoutSec: 8
                )
                DispatchQueue.main.async {
                    self.actionBusy = false
                    if let resp = resp, resp["ok"] as? Bool == true {
                        self.statusLine = "Those files are free again."
                        self.refresh()
                    } else {
                        self.statusLine = "Couldn't free them: \(resp?["error"] as? String ?? "unknown error")"
                    }
                }
            }
        } else {
            actionBusy = false
        }
    }

    var dispatchScopes: [String] {
        let typed = dispatchScope.split(separator: ",").map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
        return dispatchPlaces.sorted() + typed
    }

    /// Looks up the repository's busiest folders, its checks, and whether the task would start at once.
    func loadPlan() {
        let repo = dispatchRepo.isEmpty ? defaultWorkspace : dispatchRepo
        guard !repo.isEmpty else { return }
        let sock = socketPath
        let scopes = dispatchScopes
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = callModuleActionRPC(socketPath: sock, module: "fleet", action: "dispatch.plan", payload: ["repoDir": repo, "scopeGlobs": scopes], timeoutSec: 5)
            let row = (resp?["data"] as? [String: Any])?["plan"] as? [String: Any]
            let problem = row == nil && resp?["ok"] as? Bool == false ? resp?["error"] as? String ?? "" : ""
            DispatchQueue.main.async {
                guard repo == (self.dispatchRepo.isEmpty ? self.defaultWorkspace : self.dispatchRepo), scopes == self.dispatchScopes else { return }
                self.planProblem = problem
                guard let row = row else { return }
                let plan = FleetPlan.read(row)
                if self.plannedRepo != repo {
                    self.plannedRepo = repo
                    self.dispatchVerify = plan.check
                    if self.runners.contains(where: { $0.name == plan.runner }) { self.dispatchRunner = plan.runner }
                }
                if self.plan != plan { self.plan = plan }
            }
        }
    }

    func chooseRepo(_ root: String) {
        guard root != dispatchRepo else { return }
        dispatchRepo = root
        dispatchPlaces = []
        dispatchScope = ""
        dispatchVerify = ""
        plan = nil
        planProblem = ""
        loadPlan()
    }

    func togglePlace(_ glob: String) {
        if dispatchPlaces.remove(glob) == nil { dispatchPlaces.insert(glob) }
        loadPlan()
    }

    func submitDispatch() {
        let prompt = dispatchPrompt.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !prompt.isEmpty else { return }
        let repo = dispatchRepo.isEmpty ? defaultWorkspace : dispatchRepo
        let scopes = dispatchScopes
        let verify = dispatchVerify.trimmingCharacters(in: .whitespacesAndNewlines)
        let payload: [String: Any] = [
            "repoDir": repo,
            "prompt": prompt,
            "runner": dispatchRunner,
            "scopeGlobs": scopes,
            "verifyCmd": verify,
            "noVerify": verify.isEmpty && plan != nil,
            "landingMode": "hold",
            "strategy": dispatchStrategy
        ]
        dispatchBusy = true
        let sock = socketPath
        DispatchQueue.global(qos: .userInitiated).async {
            let resp = callModuleActionRPC(
                socketPath: sock,
                module: "fleet",
                action: "dispatch",
                payload: payload,
                timeoutSec: 8
            )
            DispatchQueue.main.async {
                self.dispatchBusy = false
                if let resp = resp, resp["ok"] as? Bool == true {
                    self.dispatchPrompt = ""
                    self.dispatchScope = ""
                    self.dispatchPlaces = []
                    self.showDispatchForm = false
                    self.startedRun = ((resp["data"] as? [String: Any])?["run"] as? [String: Any])?["id"] as? String ?? ""
                    self.statusLine = ""
                    self.refresh()
                } else {
                    self.statusLine = "Couldn't start it: \(resp?["error"] as? String ?? "Fleet isn't running")"
                }
            }
        }
    }
}

// MARK: - Fleet identity
//
// Colors come from Kith's brand (scripts/render-brand.mjs). Amber means an agent is waiting on you, green
// means work is ready to land, and everything else stays neutral. Space Grotesk is for the wordmark only.

enum FleetInk {
    static let ground = dynamic(dark: 0x141615, light: 0xFDFCFA)
    static let side = dynamic(dark: 0x1A1D1C, light: 0xF4F1EA)
    static let card = dynamic(dark: 0x191C1B, light: 0xFFFFFF)
    static let raised = dynamic(dark: 0x222625, light: 0xFFFFFF)

    static let text = dynamic(dark: 0xECEFED, light: 0x131615)
    static let muted = dynamic(dark: 0x969F9A, light: 0x5C605A)
    static let faint = dynamic(dark: 0x646C68, light: 0x9A9C94)

    static let signal = dynamic(dark: 0x35C46A, light: 0x14803F)
    static let action = dynamic(dark: 0x178A4A, light: 0x0B5D47)
    static let amber = dynamic(dark: 0xE3A140, light: 0xA86412)
    static let removed = dynamic(dark: 0xE5796A, light: 0xB23A2C)

    /// Ink at low strength, for lines, hovers and fills that must work on any surface.
    static func wash(_ strength: Double) -> Color { dynamic(dark: 0xFFFFFF, light: 0x131615).opacity(strength) }
    static let line = wash(0.08)

    private static func dynamic(dark: Int, light: Int) -> Color {
        Color(nsColor: NSColor(name: nil) { look in
            let hex = look.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light
            return NSColor(srgbRed: CGFloat(hex >> 16 & 0xFF) / 255, green: CGFloat(hex >> 8 & 0xFF) / 255, blue: CGFloat(hex & 0xFF) / 255, alpha: 1)
        })
    }
}

/// The whole window uses these four sizes.
enum FleetType {
    static let title = Font.system(size: 14, weight: .semibold)
    static let body = Font.system(size: 13)
    static let small = Font.system(size: 11.5)
    static let code = Font.system(size: 11.5, design: .monospaced)

    /// Space Grotesk from the app bundle, or the system font when it is missing.
    static let wordmark: Font = {
        guard let url = Bundle.main.url(forResource: "SpaceGrotesk", withExtension: "ttf"),
              CTFontManagerRegisterFontsForURL(url as CFURL, .process, nil) || NSFont(name: "Space Grotesk", size: 12) != nil
        else { return .system(size: 14, weight: .semibold) }
        let descriptor = NSFontDescriptor(fontAttributes: [.family: "Space Grotesk", .variation: [0x77676874: 600]]) // wght
        return NSFont(descriptor: descriptor, size: 14).map { Font($0) } ?? .system(size: 14, weight: .semibold)
    }()
}

struct FleetLockup: View {
    var body: some View {
        HStack(spacing: 6) {
            Image(nsImage: makeKithMarkImage(size: 15, template: false))
            HStack(spacing: 4) {
                Text("Kith").font(FleetType.wordmark).kerning(-0.3)
                Text("Fleet").font(FleetType.wordmark).kerning(-0.3).foregroundColor(FleetInk.muted)
            }
        }
        .fixedSize()
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Kith Fleet")
    }
}

struct FleetIcon: View {
    let client: String
    var size: CGFloat = 15
    var body: some View {
        Image(nsImage: ClientIconLibrary.shared.icon(client: client, size: size)).renderingMode(.template)
    }
}

struct FleetCounts: View {
    let added: Int
    let removed: Int
    var body: some View {
        HStack(spacing: 5) {
            if added > 0 { Text(verbatim: "+\(added)").foregroundColor(FleetInk.signal) }
            if removed > 0 { Text(verbatim: "−\(removed)").foregroundColor(FleetInk.removed) }
        }
        .font(FleetType.small.monospacedDigit())
        .fixedSize()
    }
}

struct FleetButtonStyle: ButtonStyle {
    var primary = false
    var bare = false
    var quiet = false

    func makeBody(configuration: Configuration) -> some View { Face(style: self, configuration: configuration) }

    private struct Face: View {
        let style: FleetButtonStyle
        let configuration: Configuration
        @State private var hovering = false
        @Environment(\.isEnabled) private var enabled

        var body: some View {
            let shape = RoundedRectangle(cornerRadius: 6, style: .continuous)
            configuration.label
                .font(.system(size: 12, weight: .medium))
                .foregroundColor(style.primary ? .white : (style.quiet && !hovering ? FleetInk.muted : FleetInk.text))
                .padding(.horizontal, style.bare ? 6 : 10)
                .frame(minWidth: 26, minHeight: 26)
                .background(shape.fill(fill))
                .overlay(shape.strokeBorder(style.bare ? Color.clear : FleetInk.wash(style.primary ? 0.10 : 0.09)))
                .contentShape(shape)
                .scaleEffect(configuration.isPressed ? 0.97 : 1)
                .animation(.easeOut(duration: 0.12), value: configuration.isPressed)
                .opacity(enabled ? 1 : 0.4)
                .onHover { hovering = $0 }
        }

        private var fill: Color {
            if style.primary { return FleetInk.action.opacity(hovering ? 0.88 : 1) }
            return FleetInk.wash(hovering ? 0.10 : (style.bare ? 0 : 0.05))
        }
    }
}

// MARK: - Fleet window

struct FleetHUDView: View {
    @ObservedObject var store: FleetHUDStore
    let onClose: () -> Void
    @State private var confirmingDiscard = false
    @State private var confirmingPR = false
    @State private var menuHovering = false
    @State private var searching = false
    @State private var opened: Set<Int> = [] // step groups shown in full
    @State private var atEnd = true
    @FocusState private var replying: Bool
    @FocusState private var filtering: Bool
    @FocusState private var briefing: Bool

    private let bar = FleetPanel.barHeight

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 0) {
                sidebar.frame(width: 276).background(FleetInk.side)
                divider
                Group {
                    if store.offline {
                        stopped
                    } else if !store.loaded {
                        Color.clear
                    } else if store.showDispatchForm {
                        composer
                    } else if let item = store.selectedItem {
                        // The agent on the left, its work on the right, each under its own bar.
                        // It splits before the diff arrives, so the buttons don't move under the pointer.
                        let split = !store.diffFiles.isEmpty || (store.detailFor != item.id && item.added + item.removed > 0)
                        HStack(spacing: 0) {
                            VStack(spacing: 0) {
                                toolbar(item, split: split)
                                rule
                                conversation(item).frame(maxWidth: split ? .infinity : 720, maxHeight: .infinity).frame(maxWidth: .infinity)
                            }
                            .frame(maxWidth: split ? 392 : .infinity)
                            if split {
                                divider
                                changes(item).frame(maxWidth: .infinity)
                            }
                        }
                    } else {
                        quiet
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
            rule
            statusBar
        }
        .font(FleetType.body)
        .foregroundColor(FleetInk.text)
        .background(FleetInk.ground.ignoresSafeArea())
        .background(shortcuts)
        .frame(minWidth: 980, minHeight: 560)
        .ignoresSafeArea()
    }

    private var rule: some View { Rectangle().fill(FleetInk.line).frame(height: 1) }
    private var divider: some View { Rectangle().fill(FleetInk.line).frame(width: 1) }

    // MARK: Sidebar

    private var sidebar: some View {
        VStack(spacing: 0) {
            HStack(spacing: 0) {
                FleetLockup()
                Spacer(minLength: 8)
                Button { store.showDispatchForm = true } label: { Image(systemName: "plus") }
                    .buttonStyle(FleetButtonStyle(bare: true))
                    .help("Hand off a task (⌘N)")
                    .accessibilityLabel("New task")
            }
            .padding(.leading, 90) // clear of the window buttons
            .padding(.trailing, 10)
            .frame(height: bar)

            if store.items.count > 8 || searching { HStack(spacing: 6) {
                Image(systemName: "magnifyingglass").font(.system(size: 11, weight: .medium)).foregroundColor(FleetInk.faint)
                TextField("Filter", text: $store.filter).textFieldStyle(.plain).font(.system(size: 12)).focused($filtering)
                if !store.filter.isEmpty {
                    Button { store.filter = "" } label: { Image(systemName: "xmark.circle.fill").font(.system(size: 11)) }
                        .buttonStyle(.plain)
                        .foregroundColor(FleetInk.faint)
                        .accessibilityLabel("Clear filter")
                }
            }
            .padding(.horizontal, 8)
            .frame(height: 26)
            .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(FleetInk.wash(0.05)))
            .padding(.horizontal, 10)
            .padding(.bottom, 6) }

            ScrollView {
                // Not lazy: a lazy stack keeps showing the old row when an item moves to another group.
                VStack(alignment: .leading, spacing: 1) {
                    ForEach(store.groups, id: \.root) { group in
                        HStack(spacing: 8) {
                            Text(group.name).font(.system(size: 11.5, weight: .semibold)).layoutPriority(1)
                            Spacer(minLength: 0)
                            Text(store.repos.first { $0.root == group.root }?.branch ?? "")
                                .font(.system(size: 10.5, design: .monospaced))
                                .foregroundColor(FleetInk.faint)
                                .truncationMode(.middle)
                        }
                        .lineLimit(1)
                        .foregroundColor(group.root == FleetHUDStore.waitingGroup ? FleetInk.text : FleetInk.muted)
                        .padding(EdgeInsets(top: 14, leading: 8, bottom: 5, trailing: 8))
                        ForEach(group.items) { item in
                            FleetRow(item: item, age: item.relativeAge, chosen: item.id == store.selectedItem?.id && !store.showDispatchForm) {
                                store.showDispatchForm = false
                                store.selectItem(item.id)
                            } open: {
                                store.selectItem(item.id)
                                store.jumpSelected()
                            }
                        }
                    }
                    if store.groups.isEmpty && !store.items.isEmpty {
                        Text("Nothing by that name").font(FleetType.small).foregroundColor(FleetInk.muted).padding(8)
                    }
                }
                .padding(EdgeInsets(top: 0, leading: 8, bottom: 12, trailing: 8))
            }
        }
    }

    // MARK: Toolbar

    private func toolbar(_ item: FleetHUDItem, split: Bool) -> some View {
        HStack(spacing: 8) {
            VStack(alignment: .leading, spacing: 3) {
                Text(item.title).font(FleetType.title).lineLimit(1)
                HStack(spacing: 6) {
                    Text(item.places.count > 1 ? item.places.joined(separator: ", ") : item.repoName)
                    if !item.branch.isEmpty {
                        Image(systemName: "arrow.triangle.branch").font(.system(size: 9, weight: .medium))
                        Text(item.branch).truncationMode(.middle)
                    }
                }
                .font(FleetType.small)
                .foregroundColor(FleetInk.muted)
                .lineLimit(1)
                .help(item.pid > 0 ? "\(item.checkoutPath), pid \(item.pid)" : item.checkoutPath)
            }
            Spacer(minLength: 16)
            if store.actionBusy { ProgressView().controlSize(.small).padding(.trailing, 4) }
            if !split { shipping(item) }
            actions(item)
        }
        .padding(.leading, 20)
        .padding(.trailing, 12)
        .frame(height: bar)
    }

    @ViewBuilder
    private func actions(_ item: FleetHUDItem) -> some View {
        if item.isActiveRun {
            Button("Stop") { store.cancelOrDiscardSelected() }.buttonStyle(FleetButtonStyle()).disabled(store.actionBusy)
        }
        if item.runId.isEmpty {
            Button("Open") { store.jumpSelected() }
                .buttonStyle(FleetButtonStyle())
                .keyboardShortcut("o", modifiers: .command)
                .help("Bring its window to the front (⌘O)")
        }
        let finished = !item.runId.isEmpty && !item.isActiveRun
        let holdsLocks = item.runId.isEmpty && !item.lockedFiles.isEmpty
        if finished || holdsLocks || !item.checkoutPath.isEmpty {
            Menu {
                if !item.checkoutPath.isEmpty { Button("Copy path") { store.copyPath(item.checkoutPath) } }
                if holdsLocks { Button("Free its \(item.lockedFiles.count) locked \(item.lockedFiles.count == 1 ? "file" : "files")") { store.cancelOrDiscardSelected() } }
                if finished { Button("Throw it away…") { confirmingDiscard = true } }
            } label: {
                Image(systemName: "ellipsis")
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .frame(width: 26, height: 26)
            .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(FleetInk.wash(menuHovering ? 0.10 : 0)))
            .onHover { menuHovering = $0 }
            .disabled(store.actionBusy)
            .accessibilityLabel("More actions")
            .confirmationDialog("Throw this one away? Its worktree and everything it changed go with it.", isPresented: $confirmingDiscard) {
                Button("Throw away its changes", role: .destructive) { store.cancelOrDiscardSelected() }
            }
        }
    }

    /// What you can do with the work. Only the step that makes sense now is filled in.
    @ViewBuilder
    private func shipping(_ item: FleetHUDItem) -> some View {
        let clear = item.landing?.clean ?? true
        if let pr = item.pr, let url = URL(string: pr.url), url.scheme == "https" {
            if pr.behind, !item.isActiveRun {
                Button("Push changes") { store.openPullRequest() }.buttonStyle(FleetButtonStyle(primary: clear)).disabled(store.actionBusy)
            }
            Button { NSWorkspace.shared.open(url) } label: {
                HStack(spacing: 4) {
                    Text(verbatim: "#\(pr.number)").monospacedDigit()
                    Image(systemName: "arrow.up.right").font(.system(size: 9, weight: .semibold))
                }
            }
            .buttonStyle(FleetButtonStyle(primary: clear && !pr.behind && pr.checks == "passing"))
            .help("Open pull request #\(pr.number) in your browser")
            .accessibilityLabel("Open pull request \(pr.number)")
        }
        if item.canOpenPR {
            Button("Open PR") { confirmingPR = true }
                .buttonStyle(FleetButtonStyle())
                .help("Push this branch and open a pull request")
                .accessibilityLabel("Open pull request")
                .disabled(store.actionBusy)
                .confirmationDialog("Open a pull request for this?", isPresented: $confirmingPR) {
                    Button("Push and open it") { store.openPullRequest() }
                } message: {
                    Text("This pushes \(item.branch) and uses your task as the description, so anyone who can see the repository can read it.")
                }
        }
        if item.canLand {
            Button("Land") { store.landSelected() }
                .buttonStyle(FleetButtonStyle(primary: clear && item.runStatus == "ready_to_merge"))
                .keyboardShortcut("l", modifiers: .command)
                .disabled(store.actionBusy)
                .help("Verify, then squash into the base branch (⌘L)")
        }
    }

    // MARK: Conversation

    private func conversation(_ item: FleetHUDItem) -> some View {
        VStack(spacing: 0) {
            ScrollViewReader { scroll in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 20) {
                        // A turn can be so long that what started it has scrolled out of the history.
                        if !store.history.isEmpty, !item.lastPrompt.isEmpty, !store.history.contains(where: { $0.who == "you" }) {
                            mine(item.lastPrompt)
                        }
                        ForEach(store.history) { step in
                            switch step.who {
                            case "you": mine(step.text)
                            case "agent": message(item.clientName, step.text, client: item.client)
                            case "output": output(step.text)
                            case "check", "passed", "failed": check(step)
                            default: did(step)
                            }
                        }
                        if store.history.isEmpty {
                            if !item.lastPrompt.isEmpty { mine(item.lastPrompt) }
                            if !item.lastMessage.isEmpty { message(item.clientName, item.lastMessage, client: item.client) }
                        }
                        if !item.runId.isEmpty, store.history.isEmpty, !store.logText.isEmpty { output(store.logText) }
                        if item.state == "blocked", store.history.last?.who != "failed" {
                            VStack(alignment: .leading, spacing: 6) {
                                speaker("Stuck", color: FleetInk.amber)
                                Text(item.signIn == nil ? item.subtitle : item.subtitle.components(separatedBy: ". ")[0] + ".").lineSpacing(3).textSelection(.enabled)
                                if item.signIn?.runner == "claude" {
                                    Text("The claude command has its own sign-in, separate from the Claude app.").font(FleetType.small).foregroundColor(FleetInk.muted)
                                }
                                if item.canRetry {
                                    HStack(spacing: 8) {
                                        let ready = item.signIn.map { store.signingIn.contains($0.runner) } ?? true
                                        if let signIn = item.signIn {
                                            Button("Sign in") { store.startSignIn(signIn) }.buttonStyle(FleetButtonStyle(primary: !ready)).help("Opens the sign-in in Terminal")
                                        }
                                        Button("Try again") { store.retrySelected() }.buttonStyle(FleetButtonStyle(primary: ready)).help("Start this task again")
                                    }
                                    .disabled(store.actionBusy)
                                    .padding(.top, 6)
                                }
                            }
                        }
                        if !item.runId.isEmpty, !item.lockedFiles.isEmpty {
                            VStack(alignment: .leading, spacing: 6) {
                                speaker("Staying inside")
                                Text(item.lockedFiles.joined(separator: "\n")).font(FleetType.code).lineSpacing(4).foregroundColor(FleetInk.muted)
                            }
                        }
                        if let ask = item.ask, ask.kind == "plan", !ask.detail.isEmpty {
                            VStack(alignment: .leading, spacing: 6) {
                                speaker("Plan", color: FleetInk.amber)
                                Text(fleetMarkdown(ask.detail)).lineSpacing(4).textSelection(.enabled)
                            }
                        }
                        if item.state == "working" {
                            HStack(spacing: 7) {
                                ProgressView().controlSize(.small).scaleEffect(0.7).frame(width: 12, height: 12)
                                Text(item.subtitle).font(FleetType.small).foregroundColor(FleetInk.muted).lineLimit(2)
                            }
                        }
                        Color.clear.frame(height: 1).id("end").onAppear { atEnd = true }.onDisappear { atEnd = false }
                    }
                    .padding(EdgeInsets(top: 20, leading: 20, bottom: 8, trailing: 20))
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .id(item.id)
                .onAppear { scroll.scrollTo("end", anchor: .bottom) }
                .onChange(of: item.ask) { ask in
                    if ask != nil { DispatchQueue.main.async { scroll.scrollTo("end", anchor: .bottom) } }
                }
                // Follow new entries, unless you have scrolled up to read.
                .onChange(of: store.history) { [was = store.history] _ in
                    if atEnd || was.isEmpty { DispatchQueue.main.async { scroll.scrollTo("end", anchor: .bottom) } }
                }
            }
            reply(item)
        }
        .onAppear { replying = true }
        .onChange(of: item.id) { _ in
            replying = true
            opened = []
            atEnd = true
        }
    }

    /// A run of tool calls takes one line until you open it.
    private func did(_ step: FleetStep) -> some View {
        let open = opened.contains(step.id)
        return VStack(alignment: .leading, spacing: 6) {
            Button {
                if opened.remove(step.id) == nil { opened.insert(step.id) }
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: "chevron.right")
                        .font(.system(size: 8, weight: .bold))
                        .rotationEffect(.degrees(open ? 90 : 0))
                        .opacity(step.steps.count > 1 ? 1 : 0.35)
                    Text(open || step.steps.count == 1 ? (step.steps.count == 1 ? step.steps[0] : "\(step.steps.count) steps") : "\(step.steps.count) steps, most recently \(lowerFirst(step.steps.last ?? ""))")
                        .lineLimit(1)
                }
                .font(FleetType.small)
                .foregroundColor(FleetInk.faint)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .allowsHitTesting(step.steps.count > 1)
            if open {
                Text(step.steps.joined(separator: "\n"))
                    .font(FleetType.small)
                    .lineSpacing(4)
                    .foregroundColor(FleetInk.muted)
                    .textSelection(.enabled)
                    .padding(.leading, 14)
            }
        }
    }

    private func output(_ text: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            speaker("Output")
            Text(text).font(FleetType.code).lineSpacing(3).textSelection(.enabled)
        }
    }

    /// A check on one row. Its output opens on a click, and by itself when it failed.
    private func check(_ step: FleetStep) -> some View {
        let failed = step.who == "failed"
        let open = opened.contains(step.id) != failed
        let shape = RoundedRectangle(cornerRadius: 7, style: .continuous)
        return VStack(alignment: .leading, spacing: 0) {
            Button {
                if opened.remove(step.id) == nil { opened.insert(step.id) }
            } label: {
                HStack(spacing: 8) {
                    if step.who == "check" {
                        ProgressView().controlSize(.small).scaleEffect(0.7).frame(width: 12, height: 12)
                    } else {
                        Image(systemName: failed ? "xmark" : "checkmark")
                            .font(.system(size: 10, weight: .bold))
                            .foregroundColor(failed ? FleetInk.removed : FleetInk.signal)
                            .frame(width: 12)
                    }
                    Text(step.text).font(FleetType.code).lineLimit(1)
                    Spacer(minLength: 8)
                    Text(failed ? "Didn't pass" : step.who == "check" ? "Checking" : "Passed").font(FleetType.small).foregroundColor(FleetInk.muted)
                    if !step.steps.isEmpty {
                        Image(systemName: "chevron.right").font(.system(size: 8, weight: .bold)).rotationEffect(.degrees(open ? 90 : 0)).foregroundColor(FleetInk.faint)
                    }
                }
                .padding(.horizontal, 10)
                .frame(height: 32)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(step.steps.isEmpty)
            if open, !step.steps.isEmpty {
                rule
                Text(step.steps.suffix(40).joined(separator: "\n"))
                    .font(FleetType.code)
                    .lineSpacing(3)
                    .foregroundColor(FleetInk.muted)
                    .textSelection(.enabled)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .background(shape.fill(FleetInk.card))
        .overlay(shape.strokeBorder(FleetInk.wash(0.09)))
    }

    private func speaker(_ name: String, color: Color = FleetInk.muted) -> some View {
        Text(name).font(.system(size: 11.5, weight: .medium)).foregroundColor(color)
    }

    private func message(_ name: String, _ text: String, client: String = "") -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 5) {
                if !client.isEmpty { FleetIcon(client: client, size: 12).foregroundColor(FleetInk.muted) }
                speaker(name)
            }
            Text(fleetMarkdown(text))
                .lineSpacing(4)
                .foregroundColor(FleetInk.text)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// What you said, set apart so you can find it while scrolling.
    private func mine(_ text: String) -> some View {
        Text(fleetMarkdown(text))
            .lineSpacing(4)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .padding(EdgeInsets(top: 9, leading: 12, bottom: 9, trailing: 12))
            .background(RoundedRectangle(cornerRadius: 9, style: .continuous).fill(FleetInk.wash(0.07)))
            .frame(maxWidth: .infinity, alignment: .trailing)
            .padding(.leading, 36)
            .accessibilityLabel("You: \(text)")
    }

    // MARK: Reply

    /// The question, your answer and the send button are one control.
    @ViewBuilder
    private func reply(_ item: FleetHUDItem) -> some View {
        let waiting = !item.pendingReply.isEmpty && !item.replyDelivered
        if waiting || !item.replyVia.isEmpty {
            VStack(alignment: .leading, spacing: 0) {
                if let ask = item.ask {
                    FleetAskCard(store: store, ask: ask).id(ask.id)
                    rule
                } else if item.state == "needs_input" {
                    HStack(alignment: .firstTextBaseline, spacing: 7) {
                        Text(item.subtitle)
                            .font(.system(size: 13, weight: .medium))
                            .lineSpacing(3)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(EdgeInsets(top: 11, leading: 12, bottom: 10, trailing: 12))
                    rule
                }
                if !store.selectedNotes.isEmpty { comments; rule }
                if waiting && item.ask == nil { queued(item) } else { field(item) }
            }
            .background(FleetInk.raised)
            .clipShape(RoundedRectangle(cornerRadius: 11, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 11, style: .continuous).strokeBorder(FleetInk.wash(replying ? 0.18 : 0.10)))
            .shadow(color: .black.opacity(0.10), radius: 8, y: 2)
            .padding(12)
        }
    }

    private func field(_ item: FleetHUDItem) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Group {
                let hint = replyHint(item)
                if #available(macOS 13.0, *) {
                    TextField(hint, text: $store.draft, axis: .vertical).lineLimit(1...8)
                } else {
                    TextField(hint, text: $store.draft)
                }
            }
            .textFieldStyle(.plain)
            .focused($replying)
            .onSubmit { store.sendReply() }
            HStack(spacing: 8) {
                Text(replyNote(item)).font(.system(size: 11)).foregroundColor(FleetInk.faint).lineLimit(1)
                Spacer(minLength: 0)
                Button { store.sendReply() } label: {
                    Image(systemName: item.replyVia == "paste" ? "doc.on.clipboard" : "arrow.up")
                        .font(.system(size: 11, weight: .bold))
                        .foregroundColor(draftEmpty ? FleetInk.faint : .white)
                        .frame(width: 24, height: 24)
                        .background(Circle().fill(draftEmpty ? FleetInk.wash(0.07) : FleetInk.action))
                }
                .buttonStyle(.plain)
                .disabled(store.actionBusy || draftEmpty)
                .help(item.replyVia == "paste" ? "Copy and open its window (Return)" : "Send (Return)")
                .accessibilityLabel(item.replyVia == "paste" ? "Copy reply and open its window" : "Send reply")
            }
        }
        .padding(EdgeInsets(top: 10, leading: 12, bottom: 7, trailing: 7))
    }

    /// Comments you left on the diff, which go out with the next message.
    private var comments: some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(store.selectedNotes) { note in
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text("\((note.path as NSString).lastPathComponent):\(String(note.line))")
                        .font(.system(size: 11, design: .monospaced))
                        .foregroundColor(FleetInk.faint)
                        .lineLimit(1)
                        .layoutPriority(1)
                    Text(note.text).font(FleetType.small).lineLimit(1)
                    Spacer(minLength: 0)
                    Button { var gone = note; gone.text = ""; store.setNote(gone) } label: { Image(systemName: "xmark").font(.system(size: 9, weight: .bold)) }
                        .buttonStyle(.plain)
                        .foregroundColor(FleetInk.faint)
                        .accessibilityLabel("Remove this comment")
                }
            }
        }
        .padding(EdgeInsets(top: 10, leading: 12, bottom: 9, trailing: 12))
    }

    private func queued(_ item: FleetHUDItem) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(item.pendingReply).lineLimit(4).fixedSize(horizontal: false, vertical: true)
            HStack(spacing: 6) {
                Text(item.state == "working" ? "It'll read this at its next step" : "It stopped before reading this")
                    .font(.system(size: 11))
                    .foregroundColor(FleetInk.faint)
                Spacer(minLength: 0)
                Button("Edit") { store.withdrawReply() }.buttonStyle(FleetButtonStyle(bare: true))
                if item.state != "working" {
                    Button("Copy and open") { store.pasteQueuedReply() }.buttonStyle(FleetButtonStyle())
                }
            }
            .disabled(store.actionBusy)
        }
        .padding(EdgeInsets(top: 10, leading: 12, bottom: 7, trailing: 7))
    }

    private var draftEmpty: Bool {
        store.draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && (store.selectedNotes.isEmpty || store.selectedItem?.replyVia == "answer")
    }

    private func replyHint(_ item: FleetHUDItem) -> String {
        switch (item.replyVia, item.ask?.kind) {
        case ("answer", "question"):
            let open = item.ask?.questions.first { store.picks[$0.text, default: []].isEmpty }
            if let open = open, (item.ask?.questions.count ?? 0) > 1, !open.header.isEmpty { return "\(open.header): or type your own answer" }
            return "Or answer in your own words"
        case ("answer", "plan"): return "Or ask for changes to the plan"
        case ("answer", _): return "Or say what to do instead"
        case ("followup", _): return item.canRetry ? "Message \(item.clientName)" : "Ask for changes"
        default: return "Message \(item.clientName)"
        }
    }

    private func replyNote(_ item: FleetHUDItem) -> String {
        if item.replyVia == "answer" { return item.client == "codex" ? "Or open Codex to answer there" : "You can also answer in \(item.clientName)" }
        if !store.selectedNotes.isEmpty { return store.selectedNotes.count == 1 ? "Your comment goes with it" : "Your \(store.selectedNotes.count) comments go with it" }
        if item.replyVia == "wake" { return "Starts its next turn" }
        if item.replyDelivered { return "It got your last message" }
        switch item.replyVia {
        case "next_step": return "Arrives at its next step"
        case "followup": return item.canRetry ? "Tries again with this added" : "Picks up where it left off"
        default: return "Copies this and takes you to \(item.clientName)"
        }
    }

    // MARK: Changes

    private func changes(_ item: FleetHUDItem) -> some View {
        let files = store.diffFiles
        let verdict = FleetVerdict.of(item)
        return ScrollViewReader { scroll in
            VStack(spacing: 0) {
                HStack(spacing: 8) {
                    if let verdict = verdict { standing(verdict) } else if !files.isEmpty { tally(files) }
                    Spacer(minLength: 8)
                    if verdict == nil, !files.isEmpty { expander(files) }
                    shipping(item).fixedSize()
                }
                .padding(.leading, 16)
                .padding(.trailing, 12)
                .frame(height: bar)
                .background(wash(verdict))
                rule
                if let landing = item.landing, !landing.clean { outcome(item, landing) }
                if verdict != nil, !files.isEmpty {
                    HStack(spacing: 8) { tally(files); Spacer(); expander(files) }
                        .padding(.leading, 16)
                        .padding(.trailing, 12)
                        .frame(height: 36)
                }
                if verdict != nil, !files.isEmpty { rule }
                if files.isEmpty, item.added + item.removed > 0 {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small).scaleEffect(0.7).frame(width: 12, height: 12)
                        Text("Loading the diff").font(FleetType.small).foregroundColor(FleetInk.muted)
                    }
                    .padding(.top, 20)
                    .padding(.leading, 16)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                ScrollView {
                    // One list: a file opens in place, and its name stays put while you read it.
                    LazyVStack(alignment: .leading, spacing: 0, pinnedViews: .sectionHeaders) {
                        ForEach(files) { file in
                            let open = store.openFiles.contains(file.path)
                            let notes = store.selectedNotes.filter { $0.path == file.path }
                            Section {
                                if open { FleetDiffBody(file: file, notes: notes, comment: store.canComment ? { store.setNote($0) } : nil) }
                            } header: {
                                FleetFileRow(file: file, open: open, clash: clash(file, item.landing), comments: notes.count) {
                                    if store.openFiles.remove(file.path) == nil {
                                        store.openFiles.insert(file.path)
                                    } else {
                                        // Closed from the middle of a long file, it would leave you somewhere further down.
                                        DispatchQueue.main.async { scroll.scrollTo(file.path) }
                                    }
                                }
                            }
                            .id(file.path)
                        }
                    }
                    .padding(.bottom, 16)
                }
            }
        }
    }

    private func standing(_ verdict: FleetVerdict) -> some View {
        HStack(spacing: 9) {
            Group {
                switch verdict.tone {
                case .busy: ProgressView().controlSize(.small).scaleEffect(0.7)
                case .ready: Image(systemName: "checkmark.circle.fill").foregroundColor(FleetInk.signal)
                case .caution: Image(systemName: "exclamationmark.triangle.fill").foregroundColor(FleetInk.amber)
                case .failed: Image(systemName: "xmark.circle.fill").foregroundColor(FleetInk.removed)
                case .done: Image(systemName: "checkmark").foregroundColor(FleetInk.muted)
                }
            }
            .font(.system(size: 14, weight: .semibold))
            .frame(width: 16)
            VStack(alignment: .leading, spacing: 3) {
                Text(verdict.title).font(FleetType.title)
                if !verdict.detail.isEmpty { Text(verdict.detail).font(FleetType.small).foregroundColor(FleetInk.muted).help(verdict.detail) }
            }
            .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
    }

    private func wash(_ verdict: FleetVerdict?) -> Color {
        switch verdict?.tone {
        case .ready: return FleetInk.signal.opacity(0.09)
        case .caution: return FleetInk.amber.opacity(0.08)
        case .failed: return FleetInk.removed.opacity(0.09)
        default: return .clear
        }
    }

    private func tally(_ files: [FleetDiffFile]) -> some View {
        HStack(spacing: 8) {
            Text(files.count == 1 ? "1 file changed" : "\(files.count) files changed").font(.system(size: 12, weight: .medium)).lineLimit(1)
            FleetCounts(added: files.reduce(0) { $0 + $1.added }, removed: files.reduce(0) { $0 + $1.removed })
        }
    }

    private func expander(_ files: [FleetDiffFile]) -> some View {
        let allOpen = files.allSatisfy { store.openFiles.contains($0.path) }
        return Button(allOpen ? "Collapse all" : "Expand all") { store.openFiles = allOpen ? [] : Set(files.map(\.path)) }
            .buttonStyle(FleetButtonStyle(bare: true, quiet: true))
    }

    private func clash(_ file: FleetDiffFile, _ landing: FleetLanding?) -> String {
        guard let landing = landing, !landing.clean, landing.files.contains(file.path) else { return "" }
        return landing.kind == "local" ? "You have edits" : "Conflict"
    }

    /// What stands in the way of landing, and what to do about it.
    private func outcome(_ item: FleetHUDItem, _ landing: FleetLanding) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Text(landing.reason)
                    .font(FleetType.small)
                    .lineSpacing(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
                Spacer(minLength: 8)
                if !landing.fix.isEmpty {
                    Button(landing.fix == "update" ? "Have \(item.clientName) fix it" : "Tell \(item.clientName)") { store.fixLanding() }
                        .buttonStyle(FleetButtonStyle(primary: true))
                        .disabled(store.actionBusy)
                        .help(landing.fix == "update" ? "Kith merges the latest in, and the agent settles the conflicts" : "Writes the message for you. You send it.")
                }
            }
            .padding(EdgeInsets(top: 9, leading: 16, bottom: 9, trailing: 12))
            rule
        }
    }

    // MARK: Empty, status, new task

    private var quiet: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("No agents running").font(FleetType.title)
            Text("Agents you start in a terminal or editor show up here.\nTo hand one a task, use the button or run:")
                .lineSpacing(4)
                .foregroundColor(FleetInk.muted)
            command("kith dispatch \"fix the flaky auth test\" --verify \"make test\"")
            Button("Hand off a task") { store.showDispatchForm = true }.buttonStyle(FleetButtonStyle())
        }
        .fixedSize()
    }

    private var stopped: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Fleet isn't running").font(FleetType.title)
            Text("Your agents aren't affected. To start Fleet again, run:")
                .foregroundColor(FleetInk.muted)
            command("kith install")
            Button("Try again") { store.refresh() }.buttonStyle(FleetButtonStyle())
        }
        .fixedSize()
    }

    private func command(_ text: String) -> some View {
        Text(text)
            .font(FleetType.code)
            .textSelection(.enabled)
            .padding(.horizontal, 10)
            .frame(height: 30)
            .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(FleetInk.wash(0.05)))
            .padding(.vertical, 6)
    }

    private var statusBar: some View {
        HStack(spacing: 16) {
            // With nothing in the list, the middle of the window already says so.
            Text(!store.statusLine.isEmpty ? store.statusLine : store.items.isEmpty ? "" : store.headline)
                .foregroundColor(store.statusLine.isEmpty ? FleetInk.muted : FleetInk.text)
                .lineLimit(1)
                .help(store.statusLine)
            Spacer(minLength: 12)
            // Only the keys that do something right now.
            if !store.showDispatchForm {
                if store.items.count > 1 { hint("↑↓", "Select") }
                if store.items.contains(where: { $0.isWaiting }) { hint("⌘J", "Next waiting") }
                hint("⌘N", "Hand off a task")
            }
        }
        .font(.system(size: 11))
        .padding(.horizontal, 14)
        .frame(height: 26)
        .background(FleetInk.side)
    }

    private func hint(_ keys: String, _ name: String) -> some View {
        HStack(spacing: 5) {
            Text(keys).foregroundColor(FleetInk.faint)
            Text(name).foregroundColor(FleetInk.muted)
        }
    }

    private var composer: some View {
        VStack(spacing: 0) {
            HStack {
                Text("Hand off a task").font(FleetType.title)
                Spacer()
                Button("Cancel") { store.showDispatchForm = false }.buttonStyle(FleetButtonStyle())
            }
            .padding(.leading, 20)
            .padding(.trailing, 12)
            .frame(height: bar)
            rule
            ScrollView {
                VStack(alignment: .leading, spacing: 26) {
                    brief
                    places
                    checks
                }
                .frame(maxWidth: 660, alignment: .leading)
                .padding(EdgeInsets(top: 32, leading: 24, bottom: 24, trailing: 24))
                .frame(maxWidth: .infinity)
            }
        }
        .onAppear {
            briefing = true
            store.loadPlan()
        }
    }

    /// What to do, where, who does it, and the button, in one control.
    private var brief: some View {
        let shape = RoundedRectangle(cornerRadius: 11, style: .continuous)
        return VStack(spacing: 0) {
            ZStack(alignment: .topLeading) {
                if store.dispatchPrompt.isEmpty {
                    Text("What needs doing? Describe it, or paste the error or the ticket.")
                        .foregroundColor(FleetInk.faint)
                        .padding(.leading, 5)
                        .allowsHitTesting(false)
                }
                TextEditor(text: $store.dispatchPrompt).font(FleetType.body).fleetPlainEditor().focused($briefing)
            }
            .padding(EdgeInsets(top: 12, leading: 8, bottom: 6, trailing: 8))
            .frame(height: 132)
            HStack(spacing: 6) {
                if store.repos.isEmpty {
                    TextField("Path to a repository", text: $store.dispatchRepo).fleetField().frame(maxWidth: 260).onSubmit { store.loadPlan() }
                } else {
                    picker {
                        ForEach(store.repos) { repo in Button("\(repo.name)  \(repo.branch)") { store.chooseRepo(repo.root) } }
                    } label: {
                        Text(store.repos.first { $0.root == store.dispatchRepo }?.name ?? "Pick a repository")
                    }
                }
                if let runner = store.runners.first(where: { $0.name == store.dispatchRunner }) ?? store.runners.first {
                    picker {
                        ForEach(store.runners, id: \.name) { r in Button(r.label) { store.dispatchRunner = r.name } }
                    } label: {
                        FleetIcon(client: runner.name, size: 12)
                        Text(runner.label)
                    }
                }
                Spacer(minLength: 8)
                Button(store.dispatchBusy ? "Starting…" : "Start") { store.submitDispatch() }
                    .buttonStyle(FleetButtonStyle(primary: true))
                    .keyboardShortcut(.return, modifiers: .command)
                    .disabled(store.dispatchBusy || !store.planProblem.isEmpty || store.runners.isEmpty || store.dispatchPrompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Start (⌘Return)")
            }
            .padding(8)
            rule
            outlook
        }
        .background(FleetInk.raised)
        .clipShape(shape)
        .overlay(shape.strokeBorder(FleetInk.wash(briefing ? 0.18 : 0.10)))
        .shadow(color: .black.opacity(0.10), radius: 8, y: 2)
    }

    /// What happens when you press Start.
    private var outlook: some View {
        let wait = store.plan?.wait ?? ""
        let branch = store.plan?.branch ?? ""
        let signIn = store.planProblem.isEmpty ? store.plan?.signedOut.first { $0.runner == store.dispatchRunner } : nil
        let agent = store.runners.first { $0.name == store.dispatchRunner }?.label ?? "This agent"
        let text = store.runners.isEmpty
            ? "There's no agent here to hand it to yet. Install Claude Code, Codex or Gemini CLI first."
            : !store.planProblem.isEmpty ? store.planProblem + "."
            : signIn != nil ? "\(agent) is signed out. Sign in first\(store.runners.count > 1 ? ", or pick another agent" : "")."
            : !wait.isEmpty ? wait.replacingOccurrences(of: "Waiting for", with: "It'll wait for") + ". Then it starts by itself."
            : "Starts now, on a new branch\(branch.isEmpty ? "" : " from \(branch)")."
        return HStack(alignment: .firstTextBaseline, spacing: 7) {
            VStack(alignment: .leading, spacing: 3) {
                // Full strength when it can't start, or not yet.
                Text(text).foregroundColor(store.runners.isEmpty || !store.planProblem.isEmpty || signIn != nil || !wait.isEmpty ? FleetInk.text : FleetInk.muted)
                if store.planProblem.isEmpty, let left = store.plan?.leftOut, !left.isEmpty { Text(left).foregroundColor(FleetInk.text) }
            }
            .font(FleetType.small)
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            if let signIn = signIn { Button("Sign in") { store.startSignIn(signIn) }.buttonStyle(FleetButtonStyle()).help("Opens the sign-in in Terminal") }
        }
        .padding(EdgeInsets(top: 9, leading: 12, bottom: 9, trailing: 12))
        .background(FleetInk.wash(0.02))
    }

    @ViewBuilder
    private func picker<Items: View, Face: View>(@ViewBuilder _ items: () -> Items, @ViewBuilder label: () -> Face) -> some View {
        let menu = Menu { items() } label: {
            HStack(spacing: 6) {
                label()
                Image(systemName: "chevron.down").font(.system(size: 8, weight: .bold)).foregroundColor(FleetInk.faint)
            }
        }
        if #available(macOS 13.0, *) {
            menu.menuStyle(.button).menuIndicator(.hidden).buttonStyle(FleetButtonStyle()).fixedSize()
        } else {
            menu.menuStyle(.borderlessButton).fixedSize()
        }
    }

    private var places: some View {
        VStack(alignment: .leading, spacing: 8) {
            section("Keep it to", "Tasks in different folders run side by side. Leave this empty and it gets the whole repo to itself.")
            if let places = store.plan?.places, !places.isEmpty {
                LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 6), count: 3), spacing: 6) {
                    ForEach(places) { place in
                        FleetTile(
                            title: place.name,
                            detail: place.who.isEmpty ? "\(place.changes) recent \(place.changes == 1 ? "change" : "changes")" : "Busy: \(place.who.trimmingCharacters(in: CharacterSet(charactersIn: "“”")))",
                            busy: !place.who.isEmpty,
                            chosen: store.dispatchPlaces.contains(place.glob)
                        ) { store.togglePlace(place.glob) }
                    }
                }
            }
            TextField((store.plan?.places.isEmpty ?? true) ? "Paths, like src/auth/**, src/api.ts" : "Or type paths, like src/auth/**, src/api.ts", text: $store.dispatchScope)
                .fleetField()
                .onChange(of: store.dispatchScope) { _ in store.loadPlan() }
        }
    }

    private var checks: some View {
        VStack(alignment: .leading, spacing: 8) {
            section("Check it with", "Runs when the task is done. The result shows next to the diff.")
            if let checks = store.plan?.checks, !checks.isEmpty {
                LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 6), count: 3), spacing: 6) {
                    ForEach(checks, id: \.self) { command in
                        FleetTile(title: command, chosen: store.dispatchVerify == command) {
                            store.dispatchVerify = store.dispatchVerify == command ? "" : command
                        }
                    }
                }
            }
            TextField((store.plan?.checks.isEmpty ?? true) ? "A command, like make test" : "Or type a command", text: Binding(
                get: { store.plan?.checks.contains(store.dispatchVerify) == true ? "" : store.dispatchVerify },
                set: { if !$0.isEmpty || store.plan?.checks.contains(store.dispatchVerify) != true { store.dispatchVerify = $0 } }
            )).fleetField()
        }
    }

    private func section(_ title: String, _ note: String) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(title).font(.system(size: 13, weight: .medium))
            Text(note).font(FleetType.small).foregroundColor(FleetInk.muted)
        }
        .padding(.bottom, 2)
    }

    /// With nothing typed, the arrows move through the list. Escape goes back or closes.
    private var shortcuts: some View {
        Group {
            if !store.showDispatchForm && draftEmpty {
                Button("") { store.moveSelection(-1) }.keyboardShortcut(.upArrow, modifiers: [])
                Button("") { store.moveSelection(1) }.keyboardShortcut(.downArrow, modifiers: [])
            }
            Button("") { store.showDispatchForm = true }.keyboardShortcut("n", modifiers: .command)
            Button("") {
                searching = true
                DispatchQueue.main.async { filtering = true }
            }.keyboardShortcut("f", modifiers: .command)
            Button("") { store.selectNextWaiting() }.keyboardShortcut("j", modifiers: .command)
            Button("") {
                if store.showDispatchForm { store.showDispatchForm = false } else { onClose() }
            }.keyboardShortcut(.cancelAction)
        }
        .opacity(0)
        .accessibilityHidden(true)
    }
}

/// The open prompt, with a button for each way to answer it.
struct FleetAskCard: View {
    @ObservedObject var store: FleetHUDStore
    let ask: FleetAsk

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if ask.kind == "question" {
                ForEach(Array(ask.questions.enumerated()), id: \.offset) { _, question in
                    VStack(alignment: .leading, spacing: 8) {
                        title(question.text)
                        VStack(spacing: 5) {
                            ForEach(Array(question.options.enumerated()), id: \.offset) { n, option in
                                FleetOption(
                                    option: option,
                                    chosen: store.picks[question.text, default: []].contains(option.label),
                                    key: ask.questions.count == 1 && n < 9 ? n + 1 : nil
                                ) { store.pick(option.label, for: question) }
                            }
                        }
                    }
                }
                if ask.questions.count > 1 || ask.questions.contains(where: \.multi) {
                    Button(ask.questions.count > 1 ? "Send answers" : "Send answer") { store.sendPicks() }
                        .buttonStyle(FleetButtonStyle(primary: true))
                        .keyboardShortcut(.return, modifiers: .command)
                        .disabled(!store.askComplete)
                        .help("Send (⌘Return)")
                }
            } else {
                title(ask.title)
                if !ask.reason.isEmpty {
                    Text(ask.reason).foregroundColor(FleetInk.muted).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                }
                if ask.kind == "permission", !ask.detail.isEmpty { FleetCodeBlock(text: ask.detail) }
                HStack(spacing: 6) {
                    Button(ask.kind == "plan" ? "Approve plan" : "Allow once") { store.answer(["allow": true], done: ask.kind == "plan" ? "Plan approved." : "Allowed.") }
                        .buttonStyle(FleetButtonStyle(primary: true))
                        .keyboardShortcut(.return, modifiers: .command)
                        .help("⌘Return")
                    if ask.kind == "permission" {
                        Button("Deny") { store.answer(["allow": false], done: "Told it no.") }.buttonStyle(FleetButtonStyle())
                        Spacer(minLength: 0)
                        if !ask.always.isEmpty {
                            Button("Always allow") { store.answer(["allow": true, "always": true], done: "Allowed. Saved \(ask.always).") }
                                .buttonStyle(FleetButtonStyle(bare: true, quiet: true))
                                .help("Won't ask again for: \(ask.always)")
                        }
                    }
                }
                if !ask.always.isEmpty {
                    Text("Always allow saves \(ask.always)")
                        .font(.system(size: 11))
                        .foregroundColor(FleetInk.faint)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .disabled(store.actionBusy)
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func title(_ text: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 7) {
            Text(fleetMarkdown(text))
                .font(.system(size: 13, weight: .medium))
                .lineSpacing(3)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

struct FleetOption: View {
    let option: FleetAsk.Option
    let chosen: Bool
    let key: Int?
    let choose: () -> Void
    @State private var hovering = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 7, style: .continuous)
        let button = Button(action: choose) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(option.label).font(.system(size: 12.5, weight: .medium))
                    if !option.detail.isEmpty { Text(option.detail).font(FleetType.small).foregroundColor(FleetInk.muted).lineSpacing(2) }
                }
                .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
                if chosen {
                    Image(systemName: "checkmark").font(.system(size: 10, weight: .bold))
                } else if let key = key {
                    Text("⌘\(key)").font(.system(size: 11)).foregroundColor(FleetInk.faint)
                }
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, 10)
            .padding(.vertical, 7)
            .background(shape.fill(FleetInk.wash(hovering || chosen ? 0.09 : 0.04)))
            .overlay(shape.strokeBorder(FleetInk.wash(chosen ? 0.22 : 0.08)))
            .contentShape(shape)
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .accessibilityAddTraits(chosen ? .isSelected : [])
        if let key = key {
            button.keyboardShortcut(KeyEquivalent(Character(String(key))), modifiers: .command)
        } else {
            button
        }
    }
}

/// Something you can switch on for a task: a folder or a command.
struct FleetTile: View {
    let title: String
    var detail: String = ""
    var busy = false
    let chosen: Bool
    let toggle: () -> Void
    @State private var hovering = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 7, style: .continuous)
        Button(action: toggle) {
            HStack(spacing: 8) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(title).font(FleetType.code).lineLimit(1).truncationMode(.middle)
                    if !detail.isEmpty {
                        Text(detail).font(.system(size: 11)).foregroundColor(busy ? FleetInk.amber : FleetInk.faint).lineLimit(1)
                    }
                }
                Spacer(minLength: 0)
                if chosen { Image(systemName: "checkmark").font(.system(size: 10, weight: .bold)) }
            }
            .padding(.horizontal, 10)
            .frame(height: detail.isEmpty ? 32 : 46)
            .background(shape.fill(FleetInk.wash(hovering || chosen ? 0.09 : 0.04)))
            .overlay(shape.strokeBorder(FleetInk.wash(chosen ? 0.22 : 0.08)))
            .contentShape(shape)
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help(detail.isEmpty ? title : "\(title): \(detail)")
        .accessibilityAddTraits(chosen ? .isSelected : [])
    }
}

/// A command or edit in full. Long ones scroll, since you are deciding on all of it.
struct FleetCodeBlock: View {
    let text: String

    var body: some View {
        let lines = text.reduce(1) { $1 == "\n" ? $0 + 1 : $0 } + text.count / 48
        ScrollView {
            Text(text)
                .font(FleetType.code)
                .lineSpacing(3)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(9)
        }
        .frame(height: min(CGFloat(lines) * 17 + 18, 190))
        .background(RoundedRectangle(cornerRadius: 7, style: .continuous).fill(FleetInk.wash(0.05)))
    }
}

struct FleetRow: View {
    let item: FleetHUDItem
    let age: String // passed in, so that it moves on while nothing else does
    let chosen: Bool
    let select: () -> Void
    let open: () -> Void
    @State private var hovering = false

    var body: some View {
        Button(action: select) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                FleetIcon(client: item.client)
                    .foregroundColor(tint ?? (item.state == "working" ? FleetInk.text : FleetInk.faint))
                    .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 3 }
                    .accessibilityLabel(item.clientName)
                VStack(alignment: .leading, spacing: 3) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text(item.title).font(.system(size: 12.5, weight: .medium)).lineLimit(1)
                        Spacer(minLength: 0)
                        Text(note)
                            .font(.system(size: 11).monospacedDigit())
                            .foregroundColor(FleetInk.faint)
                            .lineLimit(1)
                    }
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text(item.subtitle)
                            .font(FleetType.small)
                            .foregroundColor(FleetInk.muted)
                            .lineLimit(["needs_input", "blocked"].contains(item.state) ? 2 : 1)
                            .multilineTextAlignment(.leading)
                        Spacer(minLength: 0)
                        if let landing = item.landing, !landing.clean {
                            Image(systemName: "exclamationmark.triangle.fill").font(.system(size: 9.5)).foregroundColor(FleetInk.amber)
                                .help(landing.summary).accessibilityLabel(landing.summary)
                        }
                        if item.state != "needs_input" { FleetCounts(added: item.added, removed: item.removed) }
                    }
                }
            }
            .padding(.horizontal, 8)
            .padding(.vertical, 7)
            .background(RoundedRectangle(cornerRadius: 7, style: .continuous).fill(FleetInk.wash(chosen ? 0.09 : (hovering ? 0.045 : 0))))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .simultaneousGesture(TapGesture(count: 2).onEnded(open))
        .accessibilityAddTraits(chosen ? .isSelected : [])
    }

    private var tint: Color? {
        switch item.state {
        case "blocked", "needs_input": return FleetInk.amber
        case "ready_to_merge": return FleetInk.signal
        default: return nil
        }
    }

    private var note: String {
        switch item.state {
        case "blocked", "needs_input", "ready_to_merge": return item.repoName
        default: return age
        }
    }
}

extension View {
    func fleetField() -> some View {
        textFieldStyle(.plain)
            .font(FleetType.code)
            .padding(.horizontal, 9)
            .frame(height: 28)
            .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(FleetInk.raised))
            .overlay(RoundedRectangle(cornerRadius: 6, style: .continuous).strokeBorder(FleetInk.wash(0.10)))
    }

    @ViewBuilder
    func fleetPlainEditor() -> some View {
        if #available(macOS 13.0, *) { scrollContentBackground(.hidden) } else { self }
    }
}

func lowerFirst(_ text: String) -> String { text.prefix(1).lowercased() + text.dropFirst() }

func fleetMarkdown(_ text: String) -> AttributedString {
    (try? AttributedString(markdown: text, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))) ?? AttributedString(text)
}

// MARK: - Changed files

struct FleetDiffFile: Identifiable, Equatable {
    var id: String { path }
    let path: String
    var added = 0
    var removed = 0
    var change = Change.edited
    var lines: [String] = []
    var numbers: [Int?] = [] // line number in the new file, or the old one for removed lines

    enum Change: String { case added = "Added", deleted = "Deleted", renamed = "Renamed", edited = "Edited" }

    /// Splits `git diff` output into files, dropping git's own header lines.
    static func parse(_ diff: String) -> [FleetDiffFile] {
        var files: [FleetDiffFile] = []
        var inHunk = false
        var next = 0
        var old = 0
        for line in diff.components(separatedBy: "\n") {
            if line.hasPrefix("diff --git ") {
                let path = line.components(separatedBy: " b/").dropFirst().joined(separator: " b/")
                files.append(FleetDiffFile(path: path.isEmpty ? line : path))
                inHunk = false
                next = 0
            } else if !files.isEmpty {
                if line.hasPrefix("@@") {
                    inHunk = true
                    let start = line.components(separatedBy: " +").dropFirst().first ?? ""
                    let from = Int(start.prefix { $0.isNumber }) ?? 0
                    let before = line.components(separatedBy: " -").dropFirst().first ?? ""
                    old = Int(before.prefix { $0.isNumber }) ?? 0
                    let skipped = from - max(next, 1)
                    next = from
                    if skipped > 0 {
                        files[files.count - 1].lines.append("@@\(skipped) unmodified \(skipped == 1 ? "line" : "lines")")
                        files[files.count - 1].numbers.append(nil)
                    }
                    continue
                }
                guard inHunk else {
                    if line.hasPrefix("new file mode") { files[files.count - 1].change = .added }
                    if line.hasPrefix("deleted file mode") { files[files.count - 1].change = .deleted }
                    if line.hasPrefix("rename to ") { files[files.count - 1].change = .renamed }
                    continue
                }
                let numbered = line.hasPrefix("+") || line.hasPrefix(" ")
                files[files.count - 1].numbers.append(numbered ? next : (line.hasPrefix("-") ? old : nil))
                if numbered { next += 1 }
                if line.hasPrefix("-") || line.hasPrefix(" ") { old += 1 }
                if line.hasPrefix("+") { files[files.count - 1].added += 1 }
                if line.hasPrefix("-") { files[files.count - 1].removed += 1 }
                files[files.count - 1].lines.append(line)
            }
        }
        return files
    }
}

extension FleetDiffFile {
    /// The files it touched last come first. recent lists them oldest to newest.
    static func newestFirst(_ files: [FleetDiffFile], recent: [String]) -> [FleetDiffFile] {
        var rank: [String: Int] = [:]
        for (at, path) in recent.enumerated() { rank[path] = at }
        return files.enumerated().sorted { a, b in
            let (x, y) = (rank[a.element.path] ?? -1, rank[b.element.path] ?? -1)
            return x == y ? a.offset < b.offset : x > y
        }.map(\.element)
    }

    /// Opens files from the top until there is plenty to read.
    static func openAtFirst(_ files: [FleetDiffFile]) -> Set<String> {
        var open: Set<String> = []
        var lines = 0
        for file in files {
            if !open.isEmpty, lines + file.lines.count > 1200 { break }
            lines += file.lines.count
            open.insert(file.path)
        }
        return open
    }
}

extension FleetStep {
    /// IDs come from the time, so entries keep theirs while new ones arrive.
    static func read(_ rows: [[String: Any]]) -> [FleetStep] {
        var used: [Int: Int] = [:]
        return rows.map { row in
            let at = (row["at"] as? NSNumber)?.intValue ?? 0
            let nth = used[at, default: 0]
            used[at] = nth + 1
            return FleetStep(id: at * 100 + nth, who: row["who"] as? String ?? "", text: row["text"] as? String ?? "", steps: row["steps"] as? [String] ?? [])
        }
    }
}

// MARK: - Telling you

/// Decides when an agent is worth a notification: it has been waiting on you for a few seconds, or it
/// finished after at least a minute of work.
struct FleetWatch {
    enum Reason { case waiting, finished }

    private struct Seen {
        var state: String
        var since: Date
        var told = false
        var worked: TimeInterval = 0 // how long it worked before this state
    }

    private var seen: [String: Seen] = [:]
    private var started = false

    mutating func update(_ items: [FleetHUDItem], now: Date) -> (tell: [(item: FleetHUDItem, reason: Reason)], clear: [String]) {
        var tell: [(item: FleetHUDItem, reason: Reason)] = []
        var clear: [String] = []
        var next: [String: Seen] = [:]
        for item in items {
            // A new prompt from the same agent counts as a new state.
            let state = item.isWaiting ? "\(item.state) \(item.ask?.id ?? "")" : item.state
            var s = seen[item.id] ?? Seen(state: state, since: now, told: !started)
            if s.state != state {
                if s.told, !item.isWaiting { clear.append(item.id) }
                s = Seen(state: state, since: now, worked: s.state == "working" ? now.timeIntervalSince(s.since) : 0)
            }
            if !s.told, now.timeIntervalSince(s.since) >= 3 {
                if item.isWaiting {
                    tell.append((item, .waiting))
                    s.told = true
                } else if item.state == "idle", s.worked >= 60 {
                    tell.append((item, .finished))
                    s.told = true
                }
            }
            next[item.id] = s
        }
        clear += seen.filter { next[$0.key] == nil && $0.value.told }.map(\.key)
        seen = next
        started = true
        return (tell, clear)
    }
}

/// One line of the file list: what happened to the file, where it is, and whether it will conflict.
/// A file in the review list. It stays at the top while its diff scrolls.
struct FleetFileRow: View {
    let file: FleetDiffFile
    let open: Bool
    let clash: String // what is in the way, or empty
    let comments: Int
    let toggle: () -> Void
    @State private var hovering = false

    var body: some View {
        Button(action: toggle) {
            HStack(spacing: 8) {
                Image(systemName: "chevron.right")
                    .font(.system(size: 9, weight: .bold))
                    .rotationEffect(.degrees(open ? 90 : 0))
                    .foregroundColor(FleetInk.faint)
                    .frame(width: 10)
                Text((file.path as NSString).lastPathComponent).font(.system(size: 12, weight: .medium)).truncationMode(.middle).layoutPriority(1)
                FleetFolder(path: (file.path as NSString).deletingLastPathComponent)
                if comments > 0 {
                    HStack(spacing: 3) {
                        Image(systemName: "text.bubble").font(.system(size: 10))
                        Text("\(comments)").monospacedDigit()
                    }
                    .foregroundColor(FleetInk.muted)
                    .fixedSize()
                }
                if !clash.isEmpty {
                    Text(clash).foregroundColor(FleetInk.amber).fixedSize()
                } else if file.change != .edited {
                    Text(file.change == .added ? "New" : file.change.rawValue).foregroundColor(FleetInk.muted).fixedSize()
                }
                FleetCounts(added: file.added, removed: file.removed)
            }
            .font(FleetType.small)
            .lineLimit(1)
            .padding(.horizontal, 16)
            .frame(height: 34)
            .background(FleetInk.wash(hovering ? 0.05 : 0))
            .background(FleetInk.ground)
            .overlay(Rectangle().fill(FleetInk.line).frame(height: 1), alignment: .bottom)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help(file.path)
        .accessibilityLabel("\(file.path), \(file.change.rawValue.lowercased()), \(file.added) added, \(file.removed) removed" + (clash.isEmpty ? "" : ", \(clash.lowercased())"))
        .accessibilityValue(open ? "Open" : "Closed")
    }
}

/// A folder in the room that is left. It drops whole folders from the front, never half a name.
struct FleetFolder: View {
    let path: String

    var body: some View {
        GeometryReader { space in
            Text(Self.fit(path, width: space.size.width))
                .font(FleetType.small)
                .foregroundColor(FleetInk.faint)
                .fixedSize()
                .frame(maxHeight: .infinity)
        }
    }

    static func fit(_ path: String, width: CGFloat) -> String {
        let font = NSFont.systemFont(ofSize: 11.5)
        var parts = path.split(separator: "/")
        var text = path
        while !parts.isEmpty {
            if (text as NSString).size(withAttributes: [.font: font]).width <= width { return text }
            parts.removeFirst()
            text = "…/" + parts.joined(separator: "/")
        }
        return ""
    }
}

struct FleetDiffBody: View {
    let file: FleetDiffFile
    var notes: [FleetNote] = []
    var comment: ((FleetNote) -> Void)? = nil // nil when nothing can be sent
    @State private var writing: FleetNote? = nil
    @FocusState private var typing: Bool
    private let limit = 400

    var body: some View {
        LazyVStack(alignment: .leading, spacing: 0) {
            ForEach(Array(file.lines.prefix(limit).enumerated()), id: \.offset) { at, line in
                if line.hasPrefix("@@") {
                    Text(line.dropFirst(2))
                        .font(.system(size: 11))
                        .foregroundColor(FleetInk.faint)
                        .padding(.leading, 60)
                        .frame(maxWidth: .infinity, minHeight: 24, alignment: .leading)
                        .background(FleetInk.wash(0.03))
                } else {
                    code(line, number: file.numbers[at])
                    if let n = file.numbers[at] { noteBelow(FleetNote(path: file.path, line: n, removed: line.hasPrefix("-"), code: String(line.dropFirst()), text: "")) }
                }
            }
            if file.lines.isEmpty {
                Text("No text changes").font(.system(size: 11)).foregroundColor(FleetInk.faint).padding(EdgeInsets(top: 10, leading: 60, bottom: 10, trailing: 12))
            }
            if file.lines.count > limit {
                Text("\(file.lines.count - limit) more lines").font(.system(size: 11)).foregroundColor(FleetInk.faint).padding(EdgeInsets(top: 10, leading: 60, bottom: 10, trailing: 12))
            }
            Rectangle().fill(FleetInk.line).frame(height: 1)
        }
        .textSelection(.enabled)
    }

    /// The comment on a line, or the box to write one.
    @ViewBuilder
    private func noteBelow(_ at: FleetNote) -> some View {
        if let now = writing, now.id == at.id {
            HStack(spacing: 8) {
                TextField("What should change here?", text: Binding(get: { writing?.text ?? "" }, set: { writing?.text = $0 }))
                    .textFieldStyle(.plain)
                    .font(FleetType.small)
                    .focused($typing)
                    .onSubmit(save)
                    .onExitCommand { writing = nil }
                Button("Cancel") { writing = nil }.buttonStyle(FleetButtonStyle(bare: true, quiet: true))
                Button("Comment", action: save).buttonStyle(FleetButtonStyle())
            }
            .padding(EdgeInsets(top: 5, leading: 12, bottom: 5, trailing: 6))
            .background(RoundedRectangle(cornerRadius: 7, style: .continuous).fill(FleetInk.raised))
            .overlay(RoundedRectangle(cornerRadius: 7, style: .continuous).strokeBorder(FleetInk.wash(0.18)))
            .padding(EdgeInsets(top: 5, leading: 60, bottom: 7, trailing: 12))
        } else if let note = notes.first(where: { $0.id == at.id }) {
            Button { writing = note; DispatchQueue.main.async { typing = true } } label: {
                Text(note.text)
                    .font(FleetType.small)
                    .multilineTextAlignment(.leading)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(EdgeInsets(top: 7, leading: 12, bottom: 7, trailing: 12))
                    .background(RoundedRectangle(cornerRadius: 7, style: .continuous).fill(FleetInk.raised))
                    .overlay(RoundedRectangle(cornerRadius: 7, style: .continuous).strokeBorder(FleetInk.line))
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Edit this comment")
            .padding(EdgeInsets(top: 5, leading: 60, bottom: 7, trailing: 12))
        }
    }

    private func save() {
        guard var note = writing else { return }
        note.text = note.text.trimmingCharacters(in: .whitespacesAndNewlines)
        comment?(note)
        writing = nil
    }

    private func code(_ line: String, number: Int?) -> some View {
        let sign = line.first ?? " "
        let tint: Color? = sign == "+" ? FleetInk.signal : (sign == "-" ? FleetInk.removed : nil)
        let source = line.dropFirst().replacingOccurrences(of: "\t", with: "    ")
        let indent = source.prefix { $0 == " " }
        return HStack(alignment: .top, spacing: 0) {
            FleetLineNumber(number: number, tint: tint, comment: comment == nil ? nil : {
                guard let n = number else { return }
                let fresh = FleetNote(path: file.path, line: n, removed: sign == "-", code: String(line.dropFirst()), text: "")
                writing = notes.first { $0.id == fresh.id } ?? fresh
                DispatchQueue.main.async { typing = true }
            })
            Text(tint == nil ? "" : (sign == "-" ? "−" : "+"))
                .foregroundColor(tint ?? .clear)
                .frame(width: 20)
            // Its own column, so a long line wraps under its first character.
            if !indent.isEmpty { Text(indent).fixedSize() }
            Text(source.isEmpty ? " " : source.dropFirst(indent.count))
                .foregroundColor(tint == nil ? FleetInk.muted : FleetInk.text)
                .fixedSize(horizontal: false, vertical: true)
        }
        .font(FleetType.code)
        .padding(.vertical, 2)
        .padding(.trailing, 12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background((tint ?? .clear).opacity(0.10))
    }
}

/// A line number that turns into a comment button under the pointer. Only the gutter reacts, so the code beside
/// it can still be selected.
private struct FleetLineNumber: View {
    let number: Int?
    let tint: Color?
    let comment: (() -> Void)?
    @State private var hovering = false

    var body: some View {
        let text = Text(number.map { String($0) } ?? "").foregroundColor(tint ?? FleetInk.faint)
        if let comment = comment, number != nil {
            Button(action: comment) {
                ZStack(alignment: .trailing) {
                    text.opacity(hovering ? 0 : 1)
                    if hovering {
                        Image(systemName: "plus")
                            .font(.system(size: 9, weight: .bold))
                            .foregroundColor(.white)
                            .frame(width: 16, height: 14)
                            .background(RoundedRectangle(cornerRadius: 4, style: .continuous).fill(FleetInk.action))
                    }
                }
                .frame(width: 40, alignment: .trailing)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .onHover { hovering = $0 }
            .help("Comment on this line")
            .accessibilityLabel("Comment on line \(number ?? 0)")
        } else {
            text.frame(width: 40, alignment: .trailing)
        }
    }
}

// MARK: - Window and global hotkey (Cmd+Shift+K)

/// Fleet draws its own 52 pt bar, so the window buttons are centered in it. A toolbar would do that too, but
/// it takes the clicks meant for Fleet's buttons.
final class FleetPanel: NSPanel {
    static let barHeight: CGFloat = 52
    private var placing = false

    init() {
        super.init(
            contentRect: NSRect(x: 0, y: 0, width: 1180, height: 740),
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        title = "Kith Fleet"
        titleVisibility = .hidden
        titlebarAppearsTransparent = true
        // An ordinary window: a floating one would cover the app that Open brings forward.
        isFloatingPanel = false
        hidesOnDeactivate = false
        level = .normal
        collectionBehavior = [.moveToActiveSpace, .fullScreenAuxiliary]
        isMovableByWindowBackground = true

        // AppKit puts the buttons back whenever it lays out the title bar.
        guard let close = standardWindowButton(.closeButton) else { return }
        let center = NotificationCenter.default
        for view in [close, close.superview?.superview].compactMap({ $0 }) {
            view.postsFrameChangedNotifications = true
            center.addObserver(self, selector: #selector(placeButtons), name: NSView.frameDidChangeNotification, object: view)
        }
        for name in [NSWindow.didResizeNotification, NSWindow.didBecomeKeyNotification, NSWindow.didExitFullScreenNotification] {
            center.addObserver(self, selector: #selector(placeButtons), name: name, object: self)
        }
        placeButtons()
    }

    override func makeKeyAndOrderFront(_ sender: Any?) {
        super.makeKeyAndOrderFront(sender)
        placeButtons()
    }

    @objc private func placeButtons() {
        guard !placing, !styleMask.contains(.fullScreen),
              let bar = standardWindowButton(.closeButton)?.superview, let container = bar.superview
        else { return }
        placing = true
        defer { placing = false }
        let top = container.superview?.bounds.height ?? frame.height
        container.frame = NSRect(x: 0, y: top - Self.barHeight, width: container.frame.width, height: Self.barHeight)
        for (at, kind) in [NSWindow.ButtonType.closeButton, .miniaturizeButton, .zoomButton].enumerated() {
            guard let button = standardWindowButton(kind) else { continue }
            let y = (bar.bounds.height - button.frame.height) / 2
            button.setFrameOrigin(NSPoint(x: 18 + CGFloat(at) * 22, y: y.rounded()))
        }
    }
}

final class FleetHUDPanelController: NSObject {
    private var panel: NSPanel?
    private let store = FleetHUDStore()
    private var refreshTimer: Timer?
    private var hotKeyRef: EventHotKeyRef?
    private var hotKeyHandler: EventHandlerRef?
    private var watch = FleetWatch()
    private var watchTimer: Timer?
    private var checking = false

    var notify: ((_ item: FleetHUDItem, _ text: String) -> Void)?
    var withdraw: ((_ itemId: String) -> Void)?

    /// Keeps an eye on every agent while the window is closed too.
    func startWatching() {
        watchTimer = Timer.scheduledTimer(withTimeInterval: 4.0, repeats: true) { [weak self] _ in self?.check() }
    }

    /// kithd says something changed.
    func coreChanged() {
        if panel?.isVisible == true { store.refresh() }
    }

    private func check() {
        guard !checking, notify != nil else { return }
        checking = true
        let sock = store.socketPath
        DispatchQueue.global(qos: .utility).async { [weak self] in
            let reply = callModuleActionRPC(socketPath: sock, module: "fleet", action: "snapshot", payload: ["brief": true], timeoutSec: 5)
            let rows = ((reply?["data"] as? [String: Any])?["snapshot"] as? [String: Any])?["attention"] as? [[String: Any]]
            DispatchQueue.main.async {
                guard let self = self else { return }
                self.checking = false
                guard let items = rows?.compactMap(FleetHUDItem.read) else { return }
                let news = self.watch.update(items, now: Date())
                news.clear.forEach { self.withdraw?($0) }
                for (item, reason) in news.tell where !self.isLookingAt(item) {
                    self.notify?(item, reason == .finished ? "Finished. \(item.subtitle)" : item.subtitle)
                }
            }
        }
    }

    /// You are already looking at it, in Fleet or in the app it runs in.
    private func isLookingAt(_ item: FleetHUDItem) -> Bool {
        if panel?.isKeyWindow == true { return true }
        let app = item.host.fields["appBundleId"] as? String ?? ""
        return !app.isEmpty && NSWorkspace.shared.frontmostApplication?.bundleIdentifier == app
    }

    func configure(socketPath: String, workspace: String) {
        store.socketPath = socketPath
        store.defaultWorkspace = workspace
    }

    func registerGlobalHotKey() {
        let hotKeyID = EventHotKeyID(signature: OSType(0x4B495448), id: 1) // 'KITH'
        var eventType = EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32(kEventHotKeyPressed))
        let selfPtr = Unmanaged.passUnretained(self).toOpaque()
        let status = InstallEventHandler(
            GetApplicationEventTarget(),
            { _, _, userData in
                guard let ptr = userData else { return noErr }
                let ctrl = Unmanaged<FleetHUDPanelController>.fromOpaque(ptr).takeUnretainedValue()
                DispatchQueue.main.async { ctrl.toggle() }
                return noErr
            },
            1,
            &eventType,
            selfPtr,
            &hotKeyHandler
        )
        if status == noErr {
            // KeyCode 40 = 'K' on US ANSI layout; Cmd + Shift + K.
            RegisterEventHotKey(UInt32(kVK_ANSI_K), UInt32(cmdKey | shiftKey), hotKeyID, GetApplicationEventTarget(), 0, &hotKeyRef)
        }
    }

    func toggle() {
        if let p = panel, p.isVisible {
            hide()
        } else {
            show()
        }
    }

    /// Opens on the given agent, or else on one that waits on you.
    func show(_ itemId: String? = nil) {
        if let id = itemId ?? (store.selectedItem?.isWaiting == true ? nil : store.items.first(where: \.isWaiting)?.id) {
            store.showDispatchForm = false
            store.selectItem(id)
        }
        if panel == nil {
            let p = FleetPanel()
            p.center()
            p.setFrameAutosaveName("KithFleet")
            let view = FleetHUDView(store: store, onClose: { [weak self] in self?.hide() })
            p.contentView = NSHostingView(rootView: view)
            panel = p
        }
        store.refresh()
        refreshTimer?.invalidate()
        refreshTimer = Timer.scheduledTimer(withTimeInterval: 3.0, repeats: true) { [weak self] _ in
            self?.store.refresh()
        }
        if #available(macOS 14.0, *) {
            NSApplication.shared.activate()
        } else {
            NSApplication.shared.activate(ignoringOtherApps: true)
        }
        panel?.makeKeyAndOrderFront(nil)
    }

    func hide() {
        refreshTimer?.invalidate()
        refreshTimer = nil
        panel?.orderOut(nil)
    }

    func teardown() {
        hide()
        watchTimer?.invalidate()
        if let hk = hotKeyRef { UnregisterEventHotKey(hk) }
        if let h = hotKeyHandler { RemoveEventHandler(h) }
    }
}
