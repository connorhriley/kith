import Foundation
import Darwin

enum RadarError: Error { case launch, timeout, outputLimit, failed, invalid, commandFailed(String) }

// One view per login, shared across retained runtime versions. Kernel locks release on
// exit/crash; never delete the inode or use a stale PID to terminate another process.
final class RadarInstance {
    private let descriptor: Int32
    init?(path: String) throws {
        let fd = open(path, O_CREAT | O_RDWR | O_NOFOLLOW | O_CLOEXEC, S_IRUSR | S_IWUSR)
        guard fd >= 0 else { throw RadarError.launch }
        var info = stat()
        guard fstat(fd, &info) == 0, info.st_uid == getuid(), info.st_nlink == 1,
              info.st_mode & S_IFMT == S_IFREG else { close(fd); throw RadarError.launch }
        guard flock(fd, LOCK_EX | LOCK_NB) == 0 else {
            let busy = errno == EWOULDBLOCK
            close(fd)
            if busy { return nil }
            throw RadarError.launch
        }
        descriptor = fd
    }
    deinit { close(descriptor) }
}

private final class Capture {
    private let lock = NSLock()
    private var bytes = Data()
    private var exceeded = false
    func drain(_ handle: FileHandle) {
        while true {
            let chunk = handle.readData(ofLength: 65536)
            if chunk.isEmpty { return }
            lock.lock()
            if bytes.count + chunk.count <= 8 * 1024 * 1024 { bytes.append(chunk) }
            else { exceeded = true }
            lock.unlock()
        }
    }
    func result() throws -> Data {
        lock.lock(); defer { lock.unlock() }
        if exceeded { throw RadarError.outputLimit }
        return bytes
    }
}

private final class ActiveRadarChildren {
    static let shared = ActiveRadarChildren()
    private let lock = NSLock()
    private var pids = Set<pid_t>()

    func register(_ pid: pid_t) {
        guard pid > 0 else { return }
        lock.lock()
        pids.insert(pid)
        lock.unlock()
    }

    func unregister(_ pid: pid_t) {
        lock.lock()
        pids.remove(pid)
        lock.unlock()
    }

    func terminateAll() {
        lock.lock()
        let snapshot = Array(pids)
        pids.removeAll()
        lock.unlock()
        for pid in snapshot {
            _ = kill(pid, SIGTERM)
        }
        if !snapshot.isEmpty {
            usleep(150_000)
            for pid in snapshot {
                if kill(pid, 0) == 0 {
                    _ = kill(pid, SIGKILL)
                }
            }
        }
    }
}

func terminateActiveRadarChildren() {
    ActiveRadarChildren.shared.terminateAll()
}

/** Drain both pipes while the child runs; bound execution and reject failed/partial scans. */
func runOutput(executable: String, arguments: [String], timeout: TimeInterval = 12) throws -> Data {
    let process = Process()
    process.executableURL = URL(fileURLWithPath: executable)
    process.arguments = arguments
    let stdout = Pipe(), stderr = Pipe()
    process.standardOutput = stdout
    process.standardError = stderr
    let finished = DispatchSemaphore(value: 0)
    process.terminationHandler = { _ in finished.signal() }
    try process.run()
    let childPid = process.processIdentifier
    ActiveRadarChildren.shared.register(childPid)
    defer { ActiveRadarChildren.shared.unregister(childPid) }
    let group = DispatchGroup(), output = Capture(), errors = Capture()
    for (capture, pipe) in [(output, stdout), (errors, stderr)] {
        group.enter()
        DispatchQueue.global().async { capture.drain(pipe.fileHandleForReading); group.leave() }
    }
    if finished.wait(timeout: .now() + timeout) == .timedOut {
        process.terminate()
        if finished.wait(timeout: .now() + 1) == .timedOut {
            kill(childPid, SIGKILL)
            _ = finished.wait(timeout: .now() + 1)
        }
        _ = group.wait(timeout: .now() + 2)
        throw RadarError.timeout
    }
    guard group.wait(timeout: .now() + 2) == .success else { throw RadarError.timeout }
    let stderrData = try errors.result()
    let stdoutData = try output.result()
    guard process.terminationStatus == 0 else {
        if let detail = extractRadarFailureMessage(stdout: stdoutData, stderr: stderrData) {
            throw RadarError.commandFailed(detail)
        }
        throw RadarError.failed
    }
    return stdoutData
}

func extractRadarFailureMessage(stdout: Data, stderr: Data) -> String? {
    if !stdout.isEmpty,
       let json = try? JSONSerialization.jsonObject(with: stdout) as? [String: Any],
       let scanErrors = json["errors"] as? [[String: Any]],
       let firstMsg = scanErrors.first?["message"] as? String {
        let trimmed = firstMsg.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty { return trimmed }
    }
    if let errText = String(data: stderr, encoding: .utf8) {
        for rawLine in errText.components(separatedBy: .newlines) {
            let line = rawLine.trimmingCharacters(in: .whitespacesAndNewlines)
            if !line.isEmpty { return line }
        }
    }
    return nil
}

func radarErrorSummary(_ error: Error, timeoutSeconds: Int = 20) -> String {
    if let radarError = error as? RadarError {
        switch radarError {
        case .timeout:
            return "Poll timed out after \(timeoutSeconds)s."
        case .outputLimit:
            return "Poll output exceeded size limit."
        case .launch:
            return "Could not launch Kith CLI."
        case .invalid:
            return "Incomplete or invalid status payload."
        case .failed:
            return "Kith watch exited with an error."
        case .commandFailed(let detail):
            let trimmed = detail.trimmingCharacters(in: .whitespacesAndNewlines)
            return trimmed.isEmpty ? "Kith watch exited with an error." : radarLabel(trimmed)
        }
    }
    let desc = error.localizedDescription.trimmingCharacters(in: .whitespacesAndNewlines)
    return desc.isEmpty ? "Status unavailable for this workspace." : radarLabel(desc)
}

func runRadar(executable: String, arguments: [String], timeout: TimeInterval = 12) throws -> [String: Any] {
    let data = try runOutput(executable: executable, arguments: arguments, timeout: timeout)
    guard let json = try JSONSerialization.jsonObject(with: data) as? [String: Any] else {
        throw RadarError.invalid
    }
    if json["complete"] as? Bool != true {
        if let scanErrors = json["errors"] as? [[String: Any]],
           let firstMsg = scanErrors.first?["message"] as? String,
           !firstMsg.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            throw RadarError.commandFailed(firstMsg)
        }
        throw RadarError.invalid
    }
    guard json["ownershipComplete"] is Bool, json["coordination"] is [String: Any], json["worktrees"] is [[String: Any]],
          json["repos"] is [String], json["collisions"] is [[String: Any]], json["recentEdits"] is [[String: Any]] else {
        throw RadarError.invalid
    }
    return json
}

func defaultDaemonSocketPath() -> String {
    if let override = ProcessInfo.processInfo.environment["KITH_SOCKET"], !override.isEmpty {
        return override
    }
    if let stateDir = ProcessInfo.processInfo.environment["KITH_STATE_DIR"], !stateDir.isEmpty {
        return (stateDir as NSString).appendingPathComponent("kithd.sock")
    }
    let home = ProcessInfo.processInfo.environment["KITH_HOME"]
        ?? ProcessInfo.processInfo.environment["HOME"]
        ?? FileManager.default.homeDirectoryForCurrentUser.path
    return (home as NSString).appendingPathComponent(".local/share/kith/kithd.sock")
}

private func connectUnixSocket(path: String, timeoutSec: Int = 3) -> Int32? {
    let fd = socket(AF_UNIX, SOCK_STREAM, 0)
    guard fd >= 0 else { return nil }
    var noSigPipe: Int32 = 1
    _ = setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
    if timeoutSec > 0 {
        var tv = timeval(tv_sec: timeoutSec, tv_usec: 0)
        _ = setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
        _ = setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
    }
    var addr = sockaddr_un()
    addr.sun_family = sa_family_t(AF_UNIX)
    let pathBytes = Array(path.utf8)
    let maxLen = MemoryLayout.size(ofValue: addr.sun_path) - 1
    guard pathBytes.count <= maxLen else { close(fd); return nil }
    withUnsafeMutableBytes(of: &addr.sun_path) { rawBuf in
        for (i, byte) in pathBytes.enumerated() {
            rawBuf[i] = byte
        }
        rawBuf[pathBytes.count] = 0
    }
    let addrLen = socklen_t(MemoryLayout.size(ofValue: addr))
    let rc = withUnsafePointer(to: &addr) { ptr in
        ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
            connect(fd, sockPtr, addrLen)
        }
    }
    guard rc == 0 else { close(fd); return nil }
    return fd
}

private func writeAll(fd: Int32, data: Data) -> Bool {
    return data.withUnsafeBytes { rawBuf in
        guard let base = rawBuf.baseAddress else { return true }
        var sent = 0
        while sent < data.count {
            let n = Darwin.write(fd, base.advanced(by: sent), data.count - sent)
            if n <= 0 { return false }
            sent += n
        }
        return true
    }
}

private enum ReadLineOutcome {
    case line(Data)
    case timedOut
    case closed
}

private func readLineOutcome(fd: Int32, maxBytes: Int = 4 * 1024 * 1024) -> ReadLineOutcome {
    var out = Data()
    var buf = [UInt8](repeating: 0, count: 4096)
    while out.count < maxBytes {
        let n = Darwin.read(fd, &buf, buf.count)
        if n < 0 {
            if errno == EINTR { continue }
            if errno == EAGAIN || errno == EWOULDBLOCK { return .timedOut }
            return out.isEmpty ? .closed : .line(out)
        }
        if n == 0 { break }
        if let nl = buf[0..<n].firstIndex(of: 0x0A) {
            out.append(contentsOf: buf[0..<nl])
            return .line(out)
        }
        out.append(contentsOf: buf[0..<n])
    }
    return out.isEmpty ? .closed : .line(out)
}

private func readLineData(fd: Int32, maxBytes: Int = 4 * 1024 * 1024) -> Data? {
    if case .line(let data) = readLineOutcome(fd: fd, maxBytes: maxBytes) {
        return data
    }
    return nil
}

/// Calls kithd over its Unix domain socket directly (<2 ms cached, zero child processes).
func fetchDaemonRadarStatus(socketPath: String, directory: String, kithBinary: String) throws -> [String: Any] {
    enum RPCAttempt {
        case ok([String: Any])
        case unreachable
        case timedOut
        case invalid(String)
    }

    func rpcOnce(timeoutSec: Int) -> RPCAttempt {
        guard let fd = connectUnixSocket(path: socketPath, timeoutSec: timeoutSec) else {
            return .unreachable
        }
        defer { close(fd) }
        let reqObj: [String: Any] = ["method": "status.all", "params": ["focusDir": directory]]
        guard var payload = try? JSONSerialization.data(withJSONObject: reqObj) else {
            return .invalid("Failed to serialize status request.")
        }
        payload.append(0x0A)
        guard writeAll(fd: fd, data: payload) else {
            return .unreachable
        }
        switch readLineOutcome(fd: fd) {
        case .timedOut:
            return .timedOut
        case .closed:
            return .invalid("Daemon closed connection before replying.")
        case .line(let line):
            guard let resp = try? JSONSerialization.jsonObject(with: line) as? [String: Any] else {
                return .invalid("Invalid JSON response from Kith daemon.")
            }
            guard resp["ok"] as? Bool == true, let result = resp["result"] as? [String: Any] else {
                let errMsg = resp["error"] as? String ?? "Kith daemon returned an error."
                return .invalid(errMsg)
            }
            return .ok(adaptDaemonWorkspaceStatus(result, focusDir: directory))
        }
    }

    switch rpcOnce(timeoutSec: 8) {
    case .ok(let payload):
        return payload
    case .timedOut:
        throw RadarError.timeout
    case .invalid(let msg):
        throw RadarError.commandFailed(msg)
    case .unreachable:
        // Only try auto-starting kithd when connect() actually failed.
        if !kithBinary.isEmpty {
            _ = try? runOutput(executable: kithBinary, arguments: ["doctor", "--json"], timeout: 6)
            switch rpcOnce(timeoutSec: 8) {
            case .ok(let payload):
                return payload
            case .timedOut:
                throw RadarError.timeout
            case .invalid(let msg):
                throw RadarError.commandFailed(msg)
            case .unreachable:
                break
            }
        }
        throw RadarError.commandFailed("Kith daemon is not reachable at \(socketPath).")
    }
}

/// Adapts the Go daemon WorkspaceStatus JSON into the Radar presentation payload shape.
func adaptDaemonWorkspaceStatus(_ ws: [String: Any], focusDir: String = "") -> [String: Any] {
    let rawRepos = ws["repos"] as? [[String: Any]] ?? []
    let canonicalFocus = radarCanonicalPath(focusDir)
    var repoPaths: [String] = []
    var worktrees: [[String: Any]] = []
    var repoSummaries: [[String: Any]] = []
    var working: [[String: Any]] = []
    var queued: [[String: Any]] = []
    var using: [[String: Any]] = []
    var attention: [[String: Any]] = []
    var collisions: [[String: Any]] = []
    var recentEdits: [[String: Any]] = []
    var handoffs: [[String: Any]] = []
    var sessionKeys: [String] = []
    var totalSessions = 0
    var totalLocks = 0
    var totalDirty = 0
    var primaryBranch = ""
    var primaryMode = "main"

    for repo in rawRepos {
        let root = repo["checkoutRoot"] as? String ?? ""
        if !root.isEmpty { repoPaths.append(root) }
        let repoLabel = URL(fileURLWithPath: root).lastPathComponent
        let branch = repo["branch"] as? String ?? ""
        let mode = repo["workflowMode"] as? String ?? "main"
        if radarCanonicalPath(root) == canonicalFocus || primaryBranch.isEmpty {
            if !branch.isEmpty { primaryBranch = branch }
            primaryMode = mode
        }

        let sessions = repo["sessions"] as? [[String: Any]] ?? []
        let locks = repo["locks"] as? [[String: Any]] ?? []
        let tasks = repo["tasks"] as? [[String: Any]] ?? []
        let repoHandoffs = repo["handoffs"] as? [[String: Any]] ?? []
        let integrations = repo["integrations"] as? [[String: Any]] ?? []
        let mutexes = repo["mutexes"] as? [[String: Any]] ?? []
        let ports = repo["ports"] as? [[String: Any]] ?? []
        let managedWTs = repo["worktrees"] as? [[String: Any]] ?? []
        let dirtyCount = repo["dirtyCount"] as? Int ?? 0
        let dirtyFiles = repo["dirtyFiles"] as? [[String: Any]] ?? []
        let overlaps = repo["overlaps"] as? [[String: Any]] ?? []
        totalLocks += locks.count
        totalDirty += dirtyCount

        for ov in overlaps {
            if let fp = ov["filePath"] as? String, let ovRepos = ov["repos"] as? [String] {
                collisions.append([
                    "filePath": fp,
                    "repos": ovRepos,
                    "severity": "collision"
                ])
            }
        }

        for df in dirtyFiles.prefix(8) {
            if let p = df["path"] as? String {
                recentEdits.append([
                    "key": "\(root)/\(p)",
                    "repo": root,
                    "path": p,
                    "status": df["status"] as? String ?? "M",
                    "ageSec": 0
                ])
            }
        }

        for ho in repoHandoffs.prefix(4) {
            var enriched = ho
            enriched["repoName"] = repoLabel
            enriched["repoRoot"] = root
            if let details = ho["details"] as? [String: Any],
               let c = details["client"] as? String, !c.isEmpty {
                enriched["client"] = c
            } else if let sid = ho["sessionId"] as? String {
                enriched["client"] = inferClientFromIdentifier(sid)
            }
            handoffs.append(enriched)
        }

        for integ in integrations where (integ["status"] as? String) == "failed" {
            let src = integ["sourceBranch"] as? String ?? "branch"
            let diag = integ["diagnostics"] as? String ?? "Integration failed"
            attention.append([
                "message": "Integration failed (\(repoLabel): \(src))",
                "nextStep": diag,
                "checkout": root
            ])
        }

        for mtx in mutexes {
            using.append([
                "agentId": mtx["ownerSessionId"] as? String ?? "agent",
                "resource": "mutex:\(mtx["name"] as? String ?? "lock")",
                "detail": repoLabel
            ])
        }
        for port in ports {
            using.append([
                "agentId": port["ownerSessionId"] as? String ?? "agent",
                "resource": "port:\(port["port"] as? Int ?? 0)",
                "detail": port["serviceName"] as? String ?? repoLabel
            ])
        }

        var locksBySession: [String: [String]] = [:]
        var lockRecordsBySession: [String: [[String: Any]]] = [:]
        var sessionClientById: [String: String] = [:]
        for sess in sessions {
            let sid = sess["id"] as? String ?? ""
            let rawC = sess["client"] as? String ?? ""
            if !sid.isEmpty {
                sessionClientById[sid] = rawC.isEmpty ? inferClientFromIdentifier(sid) : rawC
            }
        }
        var repoLockRecords: [[String: Any]] = []
        for lock in locks {
            if let owner = lock["ownerSessionId"] as? String, let pat = lock["pattern"] as? String {
                locksBySession[owner, default: []].append(pat)
                var lr: [String: Any] = [:]
                lr["id"] = lock["id"] as? String ?? ""
                lr["pattern"] = pat
                lr["ownerSessionId"] = owner
                lr["ownerClient"] = sessionClientById[owner] ?? inferClientFromIdentifier(owner)
                lr["reason"] = lock["reason"] as? String ?? ""
                lockRecordsBySession[owner, default: []].append(lr)
                repoLockRecords.append(lr)
            }
        }
        var taskBySession: [String: String] = [:]
        for task in tasks {
            let status = task["status"] as? String ?? ""
            let title = task["title"] as? String ?? "Task"
            if status == "active", let owner = task["ownerSessionId"] as? String, !owner.isEmpty {
                taskBySession[owner] = title
            } else if status == "queued" {
                queued.append(["title": title, "id": task["id"] as? String ?? ""])
            }
        }

        var agentIds: [String] = []
        var sessionClients: [String] = []
        var repoLockedFiles: [String] = []
        for lock in locks {
            if let pat = lock["pattern"] as? String, !pat.isEmpty {
                repoLockedFiles.append(pat)
            }
        }
        for sess in sessions {
            let id = sess["id"] as? String ?? "agent"
            let rawClient = sess["client"] as? String ?? ""
            let client = rawClient.isEmpty ? inferClientFromIdentifier(id) : rawClient
            let wtPath = (sess["worktreePath"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? root
            let lockedForSess = locksBySession[id] ?? []
            let recentForSess = sess["recentFiles"] as? [String] ?? []
            let scopes = lockedForSess.isEmpty ? recentForSess : lockedForSess
            let firstFile = scopes.first.map { URL(fileURLWithPath: $0).lastPathComponent }
            let taskTitle = taskBySession[id]
            let title = taskTitle ?? (firstFile.map { "Editing \($0)" } ?? "Active in \(repoLabel)")
            let lastSeenAt = (sess["lastSeenAt"] as? NSNumber)?.int64Value ?? 0
            agentIds.append(id)
            sessionClients.append(client)
            sessionKeys.append(id)
            totalSessions += 1
            let sessBranch: String = {
                if let sb = sess["branch"] as? String, !sb.isEmpty { return sb }
                return branch.isEmpty ? "HEAD" : branch
            }()
            var workingEntry: [String: Any] = [:]
            workingEntry["agentId"] = id
            workingEntry["client"] = client
            workingEntry["pid"] = (sess["pid"] as? NSNumber)?.intValue ?? 0
            workingEntry["title"] = title
            workingEntry["taskTitle"] = taskTitle ?? ""
            workingEntry["checkout"] = wtPath
            workingEntry["repoRoot"] = root
            workingEntry["repoName"] = repoLabel
            workingEntry["branch"] = sessBranch
            workingEntry["scopes"] = scopes
            workingEntry["lockedFiles"] = lockedForSess
            workingEntry["lockRecords"] = lockRecordsBySession[id] ?? []
            workingEntry["recentFiles"] = recentForSess
            workingEntry["claimCount"] = lockedForSess.count
            workingEntry["lastSeenAt"] = lastSeenAt
            working.append(workingEntry)
        }

        var repoHandoffList: [[String: Any]] = []
        for ho in repoHandoffs.prefix(6) {
            var enriched = ho
            enriched["repoName"] = repoLabel
            enriched["repoRoot"] = root
            if let details = ho["details"] as? [String: Any],
               let c = details["client"] as? String, !c.isEmpty {
                enriched["client"] = c
            } else if let sid = ho["sessionId"] as? String {
                enriched["client"] = inferClientFromIdentifier(sid)
            }
            repoHandoffList.append(enriched)
        }

        var summaryEntry: [String: Any] = [:]
        summaryEntry["name"] = repoLabel
        summaryEntry["path"] = root
        summaryEntry["branch"] = branch.isEmpty ? "HEAD" : branch
        summaryEntry["workflowMode"] = mode
        summaryEntry["sessionsCount"] = sessions.count
        summaryEntry["sessionClients"] = sessionClients
        summaryEntry["locksCount"] = locks.count
        summaryEntry["lockedFiles"] = repoLockedFiles
        summaryEntry["lockRecords"] = repoLockRecords
        summaryEntry["dirtyCount"] = dirtyCount
        summaryEntry["dirtyFiles"] = dirtyFiles
        summaryEntry["overlapCount"] = overlaps.count
        summaryEntry["worktreeCount"] = managedWTs.count
        summaryEntry["managedWorktrees"] = managedWTs
        summaryEntry["handoffs"] = repoHandoffList
        repoSummaries.append(summaryEntry)

        worktrees.append([
            "path": root,
            "label": "\(repoLabel) · \(branch.isEmpty ? "primary" : branch)",
            "activity": sessions.isEmpty ? "unregistered" : "active",
            "agentIds": agentIds,
            "detail": sessions.isEmpty ? "Daemon watching; no active sessions." : "\(sessions.count) active session(s).",
            "dirtyFiles": dirtyCount,
            "sharedDirtyPaths": overlaps.count
        ])
        for wt in managedWTs {
            if let wtPath = wt["path"] as? String, !wtPath.isEmpty, wtPath != root {
                let wtBranch = wt["branch"] as? String ?? "worktree"
                worktrees.append([
                    "path": wtPath,
                    "label": "\(repoLabel) · \(wtBranch)",
                    "activity": "retained",
                    "agentIds": (wt["sessionId"] as? String).map { [$0] } ?? [],
                    "detail": "Isolated worktree (\(wt["provenance"] as? String ?? "created"))",
                    "dirtyFiles": 0,
                    "sharedDirtyPaths": 0
                ])
            }
        }
    }

    handoffs.sort { (($0["createdAt"] as? NSNumber)?.int64Value ?? 0) > (($1["createdAt"] as? NSNumber)?.int64Value ?? 0) }

    var coordination: [String: Any] = [:]
    coordination["available"] = true
    coordination["sessions"] = totalSessions
    coordination["locksCount"] = totalLocks
    coordination["dirtyCount"] = totalDirty
    coordination["branch"] = primaryBranch
    coordination["workflowMode"] = primaryMode
    coordination["enforcementMode"] = ws["enforcementMode"] as? String ?? "block"
    coordination["daemon"] = ws["daemon"] as? [String: Any] ?? [:]
    coordination["knownWorkspaces"] = ws["knownWorkspaces"] as? [String] ?? []
    coordination["recentEvents"] = ws["recentEvents"] as? [[String: Any]] ?? []
    coordination["reposCount"] = repoPaths.count
    coordination["repoSummaries"] = repoSummaries
    coordination["sessionKeys"] = sessionKeys
    coordination["working"] = working
    coordination["queued"] = queued
    coordination["waiting"] = [[String: Any]]()
    coordination["using"] = using
    coordination["attention"] = attention
    coordination["handoffs"] = Array(handoffs.prefix(10))
    return [
        "complete": true,
        "ownershipComplete": true,
        "errors": [[String: Any]](),
        "repos": repoPaths,
        "worktrees": worktrees,
        "coordination": coordination,
        "linkedContracts": [[String: Any]](),
        "contractWarnings": [String](),
        "collisions": collisions,
        "recentEdits": recentEdits
    ]
}

/// Releases a session and its locks directly via kithd.sock (<1 ms).
func clearDaemonSession(socketPath: String, repoDir: String, sessionId: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "session.clear", params: ["repoDir": repoDir, "target": sessionId])
}

/// Switches a repository's workflow mode ("main" or "worktrees") directly via kithd.sock (<1 ms).
func setDaemonWorkflowMode(socketPath: String, repoDir: String, mode: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "mode.set", params: ["repoDir": repoDir, "mode": mode])
}

/// Runs state compaction / GC silently via kithd.sock (<5 ms, no Terminal window required).
func runDaemonGC(socketPath: String, repoDir: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "gc", params: ["repoDir": repoDir, "staleDays": 30])
}

/// Updates global hook enforcement ("block", "warn", or "off") live via kithd.sock (<1 ms).
func setDaemonEnforcement(socketPath: String, mode: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "config.set", params: ["enforcement": mode])
}

/// Force-releases a single lock by ID via kithd.sock (<1 ms) without terminating the session.
func forceReleaseDaemonLock(socketPath: String, repoDir: String, lockId: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "lock.release", params: ["repoDir": repoDir, "lockId": lockId])
}

/// Releases all locks owned by a session via kithd.sock (<1 ms) while keeping the session alive.
func releaseAllSessionLocks(socketPath: String, repoDir: String, sessionId: String) {
    _ = callDaemonRPC(socketPath: socketPath, method: "claim", params: ["repoDir": repoDir, "sessionId": sessionId, "release": true])
}

/// Writes a manual handoff note into kithd via kithd.sock (<1 ms).
func writeDaemonHandoff(socketPath: String, repoDir: String, kind: String, summary: String) -> Bool {
    let resp = callDaemonRPC(socketPath: socketPath, method: "handoff.write", params: [
        "repoDir": repoDir,
        "sessionId": "user-menubar",
        "kind": kind,
        "summary": summary
    ])
    return resp?["ok"] as? Bool == true
}

/// Creates a new Kith-isolated worktree with .env carryover via kithd.sock; returns its checkout path on success.
func createDaemonWorktree(socketPath: String, repoDir: String) -> (path: String?, error: String?) {
    guard let resp = callDaemonRPC(socketPath: socketPath, method: "worktree.create", params: ["repoDir": repoDir], timeoutSec: 15) else {
        return (nil, "Daemon unreachable.")
    }
    if resp["ok"] as? Bool == true, let result = resp["result"] as? [String: Any], let p = result["path"] as? String {
        return (p, nil)
    }
    return (nil, resp["error"] as? String ?? "Failed to create worktree.")
}

/// Safely removes a Kith-managed worktree via kithd.sock (refuses dirty/active worktrees).
func removeDaemonWorktree(socketPath: String, repoDir: String, path: String) -> String? {
    guard let resp = callDaemonRPC(socketPath: socketPath, method: "worktree.remove", params: ["repoDir": repoDir, "path": path, "force": false], timeoutSec: 15) else {
        return "Daemon unreachable."
    }
    if resp["ok"] as? Bool == true { return nil }
    return resp["error"] as? String ?? "Could not remove worktree."
}

/// Integrates a worktree branch into primary checkout via staged merge queue over kithd.sock.
func integrateDaemonBranch(socketPath: String, repoDir: String, sourceBranch: String) -> (ok: Bool, detail: String) {
    guard let resp = callDaemonRPC(socketPath: socketPath, method: "integrate", params: ["repoDir": repoDir, "sourceBranch": sourceBranch], timeoutSec: 60) else {
        return (false, "Daemon unreachable.")
    }
    if resp["ok"] as? Bool == true, let res = resp["result"] as? [String: Any] {
        let merged = res["ok"] as? Bool == true
        let diag = res["diagnostics"] as? String ?? ""
        let commit = res["resultCommit"] as? String ?? ""
        if merged {
            return (true, commit.isEmpty ? "Merged \(sourceBranch)." : "Merged \(sourceBranch) (\(String(commit.prefix(8)))).")
        }
        return (false, diag.isEmpty ? "Integration failed for \(sourceBranch)." : diag)
    }
    return (false, resp["error"] as? String ?? "Integration failed.")
}

private func callDaemonRPC(socketPath: String, method: String, params: [String: Any], timeoutSec: Int = 3) -> [String: Any]? {
    guard let fd = connectUnixSocket(path: socketPath, timeoutSec: timeoutSec) else { return nil }
    defer { close(fd) }
    let reqObj: [String: Any] = ["method": method, "params": params]
    guard var payload = try? JSONSerialization.data(withJSONObject: reqObj) else { return nil }
    payload.append(0x0A)
    guard writeAll(fd: fd, data: payload),
          let line = readLineData(fd: fd),
          let resp = try? JSONSerialization.jsonObject(with: line) as? [String: Any] else { return nil }
    return resp
}

struct ClientIntegrationStatus {
    let brandKey: String
    let name: String
    let connected: Bool
    let detail: String
}

/// Zero-subprocess read-only check of installed client hook & MCP configs on disk.
func inspectClientIntegrations() -> [ClientIntegrationStatus] {
    let fm = FileManager.default
    let home = fm.homeDirectoryForCurrentUser.path
    func fileContains(_ rel: String, _ needle: String) -> Bool {
        let p = (home as NSString).appendingPathComponent(rel)
        guard let data = fm.contents(atPath: p), let text = String(data: data, encoding: .utf8) else { return false }
        return text.contains(needle)
    }
    let claudeHooks = fileContains(".claude/settings.json", "kith")
    let claudeMCP = fileContains(".claude.json", "\"kith\"")
    let cursorHooks = fileContains(".cursor/hooks.json", "kith")
    let cursorMCP = fileContains(".cursor/mcp.json", "\"kith\"")
    let agyMCP = fileContains(".gemini/config/mcp_config.json", "\"kith\"")
    let codexMCP = fileContains(".codex/config.toml", "kith")
    let daemonPlist = fm.fileExists(atPath: (home as NSString).appendingPathComponent("Library/LaunchAgents/dev.kith.daemon.plist"))
    let radarPlist = fm.fileExists(atPath: (home as NSString).appendingPathComponent("Library/LaunchAgents/dev.kith.radar.plist"))

    return [
        ClientIntegrationStatus(
            brandKey: "claude",
            name: "Claude Code",
            connected: claudeHooks || claudeMCP,
            detail: claudeHooks && claudeMCP ? "Hooks + MCP" : (claudeHooks ? "Hooks only" : (claudeMCP ? "MCP only" : "Not configured"))
        ),
        ClientIntegrationStatus(
            brandKey: "cursor",
            name: "Cursor",
            connected: cursorHooks || cursorMCP,
            detail: cursorHooks && cursorMCP ? "Hooks + MCP" : (cursorHooks ? "Hooks only" : (cursorMCP ? "MCP only" : "Not configured"))
        ),
        ClientIntegrationStatus(
            brandKey: "antigravity",
            name: "Antigravity",
            connected: agyMCP,
            detail: agyMCP ? "MCP" : "Not configured"
        ),
        ClientIntegrationStatus(
            brandKey: "codex",
            name: "Codex",
            connected: codexMCP,
            detail: codexMCP ? "MCP" : "Not configured"
        ),
        ClientIntegrationStatus(
            brandKey: "terminal",
            name: "LaunchAgent Autostart",
            connected: daemonPlist && radarPlist,
            detail: daemonPlist && radarPlist ? "Active" : "Not installed"
        )
    ]
}

func formatCompactBytes(_ bytes: Int64) -> String {
    if bytes <= 0 { return "0 KB" }
    if bytes < 1024 * 1024 { return "\(max(1, bytes / 1024)) KB" }
    return String(format: "%.1f MB", Double(bytes) / (1024.0 * 1024.0))
}

func formatActivityEvent(_ ev: [String: Any]) -> (title: String, subtitle: String, symbol: String) {
    let kind = ev["eventType"] as? String ?? "event"
    let repoName = ev["repoName"] as? String ?? ""
    let payload = ev["payload"] as? [String: Any] ?? [:]
    let ts = (ev["timestamp"] as? NSNumber)?.int64Value ?? 0
    let age = radarRelativeTime(epochMs: ts)

    let (label, sym, detail): (String, String, String) = {
        switch kind {
        case "lock_conflict":
            let fp = payload["filePath"] as? String ?? "file"
            return ("Conflict blocked", "exclamationmark.triangle", URL(fileURLWithPath: fp).lastPathComponent)
        case "lock_released":
            let pat = payload["pattern"] as? String ?? "file"
            return ("Lock released", "lock.open", URL(fileURLWithPath: pat).lastPathComponent)
        case "session_joined":
            let c = radarAgentDisplayName(ev["sessionId"] as? String ?? "", client: payload["client"] as? String)
            return ("\(c) joined", "person.badge.plus", "")
        case "session_completed", "session_cleared", "session_dead":
            let c = radarAgentDisplayName(ev["sessionId"] as? String ?? "", client: payload["client"] as? String)
            let verb = kind == "session_cleared" ? "released" : (kind == "session_dead" ? "exited" : "finished")
            return ("\(c) \(verb)", "person.badge.minus", "")
        case "handoff_written":
            let sum = (payload["summary"] as? String ?? "").replacingOccurrences(of: "\n", with: " ")
            return ("Handoff saved", "note.text", String(sum.prefix(40)))
        case "worktree_created":
            let br = payload["branch"] as? String ?? "worktree"
            return ("Worktree created", "arrow.triangle.branch", br)
        case "integration_succeeded":
            let br = payload["sourceBranch"] as? String ?? "branch"
            return ("Branch merged", "checkmark.circle", br)
        case "integration_failed":
            let br = payload["sourceBranch"] as? String ?? "branch"
            return ("Merge failed", "xmark.circle", br)
        case "commit":
            let msg = payload["message"] as? String ?? ""
            return ("Scoped commit", "checkmark.seal", String(msg.prefix(38)))
        default:
            return (kind.replacingOccurrences(of: "_", with: " ").capitalized, "clock", "")
        }
    }()

    let title = repoName.isEmpty ? label : "\(label) · \(repoName)"
    let subParts = [detail, age].filter { !$0.isEmpty }
    return (title, subParts.joined(separator: " · "), sym)
}

/// Formats a crisp markdown coordination brief suitable for pasting into any AI session.
func formatWorkspaceBriefMarkdown(watchDir: String, coordination: [String: Any]) -> String {
    let wsName = URL(fileURLWithPath: watchDir).lastPathComponent
    var lines: [String] = ["# Kith Brief: \(wsName)"]
    let working = coordination["working"] as? [[String: Any]] ?? []
    let repos = coordination["repoSummaries"] as? [[String: Any]] ?? []
    let handoffs = coordination["handoffs"] as? [[String: Any]] ?? []

    if !working.isEmpty {
        lines.append("\n## Active Agents (\(working.count))")
        for row in working {
            let client = radarAgentDisplayName(row["agentId"] as? String ?? "agent", client: row["client"] as? String)
            let repo = row["repoName"] as? String ?? ""
            let locks = row["lockedFiles"] as? [String] ?? []
            let task = row["taskTitle"] as? String ?? ""
            var desc = "- **\(client)**" + (repo.isEmpty ? "" : " (`\(repo)`)")
            if !task.isEmpty { desc += ": \(task)" }
            if !locks.isEmpty {
                let sample = locks.prefix(4).joined(separator: ", ")
                desc += " (\(locks.count) lock(s): \(sample)\(locks.count > 4 ? ", ..." : ""))"
            }
            lines.append(desc)
        }
    }

    if !repos.isEmpty {
        lines.append("\n## Repositories (\(repos.count))")
        for r in repos {
            let name = r["name"] as? String ?? "repo"
            let branch = r["branch"] as? String ?? "main"
            let mode = r["workflowMode"] as? String ?? "main"
            let dirty = r["dirtyCount"] as? Int ?? 0
            let locks = r["locksCount"] as? Int ?? 0
            lines.append("- `\(name)` (`\(branch)`, mode: `\(mode)`): \(dirty) changed, \(locks) locked")
        }
    }

    if !handoffs.isEmpty {
        lines.append("\n## Recent Handoffs")
        for ho in handoffs.prefix(5) {
            let repo = ho["repoName"] as? String ?? ""
            let kind = ho["kind"] as? String ?? "note"
            let summary = (ho["summary"] as? String ?? "").replacingOccurrences(of: "\n", with: " ")
            lines.append("- [\(repo.isEmpty ? kind : "\(repo) · \(kind)")] \(summary)")
        }
    }
    return lines.joined(separator: "\n")
}

/// Blocks on a background thread subscribed to kithd push updates (0% idle CPU).
final class DaemonSubscriber {
    private let socketPath: String
    private let onUpdate: () -> Void
    private let lock = NSLock()
    private var stopped = false
    private var activeFd: Int32 = -1

    init(socketPath: String, onUpdate: @escaping () -> Void) {
        self.socketPath = socketPath
        self.onUpdate = onUpdate
    }

    func start() {
        DispatchQueue.global(qos: .utility).async { [weak self] in
            self?.runLoop()
        }
    }

    func stop() {
        lock.lock()
        stopped = true
        let fd = activeFd
        activeFd = -1
        lock.unlock()
        if fd >= 0 {
            _ = shutdown(fd, SHUT_RDWR)
            close(fd)
        }
    }

    private func isStopped() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return stopped
    }

    private func runLoop() {
        while !isStopped() {
            guard let fd = connectUnixSocket(path: socketPath, timeoutSec: 0) else {
                Thread.sleep(forTimeInterval: 1.5)
                continue
            }
            lock.lock()
            if stopped {
                lock.unlock()
                close(fd)
                return
            }
            activeFd = fd
            lock.unlock()

            let subMsg = Data("{\"method\":\"subscribe\"}\n".utf8)
            if writeAll(fd: fd, data: subMsg) {
                var buf = [UInt8](repeating: 0, count: 1024)
                while !isStopped() {
                    let n = Darwin.read(fd, &buf, buf.count)
                    if n <= 0 { break }
                    if buf[0..<n].contains(0x0A) {
                        onUpdate()
                    }
                }
            }

            lock.lock()
            if activeFd == fd { activeFd = -1 }
            lock.unlock()
            close(fd)
            if !isStopped() {
                Thread.sleep(forTimeInterval: 1.0)
            }
        }
    }
}

// Shared with the native presentation checks; counts describe paths, never urgency.
func radarTitle(paths: Int, ownershipAvailable: Bool) -> String {
    return "Kith" + (paths > 0 ? " (\(paths) paths)" : "") + (ownershipAvailable ? "" : " (?)")
}
func worktreeActivity(_ activity: String) -> String {
    switch activity {
    case "active": return "Active Kith lease"
    case "retained": return "Retained (inspect before cleanup)"
    case "unregistered": return "No Kith session"
    default: return "Ownership unavailable"
    }
}
func radarLabel(_ text: String) -> String {
    return String(text.prefix(140)).replacingOccurrences(of: "\n", with: "↵").replacingOccurrences(of: "\r", with: "↵")
}
let overlapExplanation = "Different/unverified dirty copies; merge not verified."

func sharedPathsLabel(_ count: Int) -> String { return "\(count) shared paths" }
func recentEditsLabel(_ count: Int) -> String { return "File mtimes within 5m: showing \(min(count, 6)) of \(count)" }

func coordinationHeadline(tasks: Int, sessions: Int) -> String {
    if tasks > 0 { return "Coordinating \(tasks) task\(tasks == 1 ? "" : "s")" }
    return sessions > 0 ? "\(sessions) session\(sessions == 1 ? "" : "s") recorded; no task started" : "Watching only: no active Kith tasks"
}
func coordinationTitle(_ view: [String: Any], available: Bool) -> String {
    guard available && view["available"] as? Bool == true else { return "Kith · unavailable" }
    if !(view["attention"] as? [[String: Any]] ?? []).isEmpty { return "Kith · needs attention" }
    let tasks = (view["working"] as? [[String: Any]] ?? []).count
    return tasks > 0 ? "Kith · \(tasks) task\(tasks == 1 ? "" : "s")" : "Kith · watching"
}

// A selection generation also rejects A -> B -> A late completions.
struct RadarSelection {
    private(set) var path = ""
    private(set) var revision: UInt64 = 0
    mutating func select(_ directory: String) {
        path = URL(fileURLWithPath: directory).standardized.path
        revision &+= 1
    }
    func accepts(_ capturedRevision: UInt64) -> Bool { capturedRevision == revision }
}

enum RadarSessionState: Int, Comparable {
    case blocked = 0
    case ready = 1
    case working = 2
    case idle = 3

    static func < (lhs: RadarSessionState, rhs: RadarSessionState) -> Bool {
        lhs.rawValue < rhs.rawValue
    }

    var label: String {
        switch self {
        case .blocked: return "Blocked"
        case .ready: return "Ready for review"
        case .working: return "Working"
        case .idle: return "Idle"
        }
    }
}

struct RadarSessionItem {
    let id: String
    let title: String
    let state: RadarSessionState
    let detail: String
    let checkoutPath: String
    let scopes: [String]
}

struct RadarBlockedTarget {
    let name: String
    let path: String
}

func radarCanonicalPath(_ raw: String) -> String {
    guard !raw.isEmpty else { return "" }
    return URL(fileURLWithPath: raw).standardized.path
}

func inferClientFromIdentifier(_ raw: String) -> String {
    let lower = raw.lowercased()
    if lower.contains("claude") { return "claude" }
    if lower.contains("antigravity") || lower.contains("agy") { return "antigravity" }
    if lower.contains("gemini") { return "gemini" }
    if lower.contains("cursor") { return "cursor" }
    if lower.contains("codex") || lower.contains("openai") || lower.contains("chatgpt") { return "codex" }
    if lower.contains("devin") { return "devin" }
    if lower.contains("opencode") { return "opencode" }
    if lower.contains("vscode") || lower.contains("copilot") { return "vscode" }
    if lower.contains("grok") { return "grok" }
    return "cli"
}

func radarRelativeTime(epochMs: Int64, now: Date = Date()) -> String {
    guard epochMs > 0 else { return "" }
    let elapsed = max(0, Int(now.timeIntervalSince1970 - Double(epochMs) / 1000.0))
    if elapsed < 10 { return "just now" }
    if elapsed < 60 { return "\(elapsed)s ago" }
    let mins = elapsed / 60
    if mins < 60 { return "\(mins)m ago" }
    let hours = mins / 60
    if hours < 24 { return "\(hours)h ago" }
    let days = hours / 24
    if days < 14 { return "\(days)d ago" }
    return "\(days / 7)w ago"
}

func radarAgentDisplayName(_ agentId: String, client: String? = nil) -> String {
    func normalizeClient(_ raw: String) -> String {
        let lower = raw.lowercased()
        if lower.contains("claude") { return "Claude" }
        if lower.contains("antigravity") || lower.contains("agy") { return "Antigravity" }
        if lower.contains("gemini") { return "Gemini" }
        if lower.contains("cursor") { return "Cursor" }
        if lower.contains("codex") || lower.contains("openai") || lower.contains("chatgpt") { return "Codex" }
        if lower.contains("devin") { return "Devin" }
        if lower.contains("opencode") { return "OpenCode" }
        if lower.contains("vscode") { return "VS Code" }
        if lower.contains("grok") { return "Grok" }
        if lower == "cli" { return "CLI" }
        if lower == "mcp" { return "MCP" }
        return raw.prefix(1).uppercased() + raw.dropFirst()
    }
    if let client = client, !client.isEmpty, client != "unknown", client != "auto" {
        return normalizeClient(client)
    }
    if agentId.lowercased().hasPrefix("auto-") {
        let parts = agentId.split(separator: "-")
        if parts.count >= 3 {
            let middle = parts[1..<(parts.count - 1)].joined(separator: "-")
            if !middle.isEmpty { return normalizeClient(middle) }
        }
        return "Agent"
    }
    let inferred = inferClientFromIdentifier(agentId)
    if inferred != "cli" {
        return normalizeClient(inferred)
    }
    return agentId.isEmpty ? "Agent" : agentId
}

func extractFailedIntegrationAgent(_ message: String) -> String? {
    let prefix = "Integration did not pass: "
    guard message.hasPrefix(prefix) else { return nil }
    let agent = message.dropFirst(prefix.count).trimmingCharacters(in: .whitespacesAndNewlines)
    return agent.isEmpty ? nil : agent
}

func deriveRadarSessions(
    coordination: [String: Any],
    worktrees: [[String: Any]],
    collisions: [[String: Any]],
    recentEdits: [[String: Any]],
    watchDir: String
) -> [RadarSessionItem] {
    let canonicalWatchDir = radarCanonicalPath(watchDir)
    let working = coordination["working"] as? [[String: Any]] ?? []
    let attention = coordination["attention"] as? [[String: Any]] ?? []

    var recentEditRepos = Set<String>()
    for edit in recentEdits {
        if let repo = edit["repo"] as? String, !repo.isEmpty {
            recentEditRepos.insert(radarCanonicalPath(repo))
        }
    }

    var collisionRepos = Set<String>()
    for collision in collisions {
        for repo in collision["repos"] as? [String] ?? [] {
            if !repo.isEmpty { collisionRepos.insert(radarCanonicalPath(repo)) }
        }
    }

    var failedAgents = Set<String>()
    for row in attention {
        if let msg = row["message"] as? String, let agent = extractFailedIntegrationAgent(msg) {
            failedAgents.insert(agent)
        }
    }

    var worktreesByPath: [String: [String: Any]] = [:]
    var worktreesByAgent: [String: [String: Any]] = [:]
    for wt in worktrees {
        guard let rawPath = wt["path"] as? String, !rawPath.isEmpty else { continue }
        let stdPath = radarCanonicalPath(rawPath)
        worktreesByPath[stdPath] = wt
        for agentId in wt["agentIds"] as? [String] ?? [] {
            if worktreesByAgent[agentId] == nil {
                worktreesByAgent[agentId] = wt
            }
        }
    }

    var items: [RadarSessionItem] = []
    var seenAgents = Set<String>()
    var seenCheckouts = Set<String>()

    for row in working {
        let agentId = row["agentId"] as? String ?? "Agent"
        let client = row["client"] as? String
        let taskTitle = row["title"] as? String ?? "Task"
        let rawCheckout = row["checkout"] as? String ?? watchDir
        let checkout = radarCanonicalPath(rawCheckout)
        let scopes = row["scopes"] as? [String] ?? []
        let wt = worktreesByPath[checkout] ?? worktreesByAgent[agentId]
        let dirty = wt?["dirtyFiles"] as? Int
        let shared = wt?["sharedDirtyPaths"] as? Int ?? 0
        let hasFailed = failedAgents.contains(agentId)
        let hasOverlap = collisionRepos.contains(checkout) || shared > 0
        let hasRecentEdit = recentEditRepos.contains(checkout)

        let state: RadarSessionState
        if hasFailed || hasOverlap {
            state = .blocked
        } else if hasRecentEdit {
            state = .working
        } else if let d = dirty, d > 0 {
            state = .ready
        } else {
            state = .working
        }

        let detail: String
        if hasFailed {
            detail = "Integration check failed"
        } else if hasOverlap {
            detail = "Overlapping dirty files across checkouts"
        } else if !scopes.isEmpty {
            detail = "Claimed: \(scopes.joined(separator: ", "))"
        } else if let d = dirty, d > 0 {
            detail = "\(d) changed file\(d == 1 ? "" : "s")"
        } else {
            detail = "No file claims yet"
        }

        let displayName = radarAgentDisplayName(agentId, client: client)
        items.append(RadarSessionItem(
            id: "task:\(agentId):\(taskTitle)",
            title: "\(displayName): \(taskTitle)",
            state: state,
            detail: detail,
            checkoutPath: checkout,
            scopes: scopes
        ))
        seenAgents.insert(agentId)
        seenCheckouts.insert(checkout)
    }

    for wt in worktrees {
        guard let rawPath = wt["path"] as? String, !rawPath.isEmpty else { continue }
        let path = radarCanonicalPath(rawPath)
        let activity = wt["activity"] as? String ?? "unknown"
        let label = wt["label"] as? String ?? URL(fileURLWithPath: path).lastPathComponent
        let dirty = wt["dirtyFiles"] as? Int
        let shared = wt["sharedDirtyPaths"] as? Int ?? 0
        let agentIds = wt["agentIds"] as? [String] ?? []
        let hasRecentEdit = recentEditRepos.contains(path)
        let checkoutName = URL(fileURLWithPath: path).lastPathComponent

        if activity == "active" {
            let remaining = agentIds.filter { !seenAgents.contains($0) }
            if !remaining.isEmpty {
                for agentId in remaining {
                    let hasFailed = failedAgents.contains(agentId)
                    let hasOverlap = collisionRepos.contains(path) || shared > 0
                    let state: RadarSessionState
                    if hasFailed || hasOverlap {
                        state = .blocked
                    } else if hasRecentEdit {
                        state = .working
                    } else if let d = dirty, d > 0 {
                        state = .ready
                    } else {
                        state = .idle
                    }

                    let baseName = radarAgentDisplayName(agentId)
                    let title = (path != canonicalWatchDir && !baseName.contains(checkoutName))
                        ? "\(baseName) (\(checkoutName))"
                        : baseName
                    let detail: String
                    if hasFailed {
                        detail = "Integration check failed"
                    } else if hasOverlap {
                        detail = "Overlapping dirty files across checkouts"
                    } else if let d = dirty, d > 0 {
                        detail = "\(d) changed file\(d == 1 ? "" : "s")"
                    } else {
                        detail = worktreeActivity(activity)
                    }

                    items.append(RadarSessionItem(
                        id: "agent:\(agentId):\(path)",
                        title: title,
                        state: state,
                        detail: detail,
                        checkoutPath: path,
                        scopes: []
                    ))
                    seenAgents.insert(agentId)
                    seenCheckouts.insert(path)
                }
            } else if agentIds.isEmpty && !seenCheckouts.contains(path) {
                let hasOverlap = collisionRepos.contains(path) || shared > 0
                let state: RadarSessionState
                if hasOverlap {
                    state = .blocked
                } else if hasRecentEdit {
                    state = .working
                } else if let d = dirty, d > 0 {
                    state = .ready
                } else {
                    state = .idle
                }
                let detail = (dirty ?? 0) > 0
                    ? "\(dirty!) changed file\(dirty == 1 ? "" : "s")"
                    : worktreeActivity(activity)
                items.append(RadarSessionItem(
                    id: "active-wt:\(path)",
                    title: label,
                    state: state,
                    detail: detail,
                    checkoutPath: path,
                    scopes: []
                ))
                seenCheckouts.insert(path)
            }
        } else if activity == "retained" && !seenCheckouts.contains(path) {
            let hasFailed = agentIds.contains { failedAgents.contains($0) }
            let hasOverlap = collisionRepos.contains(path) || shared > 0
            let hasDirty = (dirty ?? 0) > 0
            if hasFailed || hasOverlap || hasDirty {
                let state: RadarSessionState
                if hasFailed || hasOverlap {
                    state = .blocked
                } else if hasRecentEdit {
                    state = .working
                } else {
                    state = .ready
                }
                let detail: String
                if hasFailed {
                    detail = "Integration check failed; inspect saved worktree"
                } else if hasOverlap {
                    detail = "Overlapping dirty files in retained checkout"
                } else if let d = dirty, d > 0 {
                    detail = "\(d) uncommitted file\(d == 1 ? "" : "s") in retained checkout"
                } else {
                    detail = worktreeActivity(activity)
                }
                items.append(RadarSessionItem(
                    id: "retained-wt:\(path)",
                    title: label,
                    state: state,
                    detail: detail,
                    checkoutPath: path,
                    scopes: []
                ))
                seenCheckouts.insert(path)
            }
        }
    }

    return items.enumerated()
        .sorted { lhs, rhs in
            if lhs.element.state != rhs.element.state {
                return lhs.element.state < rhs.element.state
            }
            return lhs.offset < rhs.offset
        }
        .map { $0.element }
}

func deriveBlockedTargets(
    collisions: [[String: Any]],
    attention: [[String: Any]],
    worktrees: [[String: Any]],
    watchDir: String
) -> [RadarBlockedTarget] {
    let canonicalWatchDir = radarCanonicalPath(watchDir)
    var worktreesByAgent: [String: String] = [:]
    for wt in worktrees {
        guard let rawPath = wt["path"] as? String, !rawPath.isEmpty else { continue }
        let stdPath = radarCanonicalPath(rawPath)
        for agentId in wt["agentIds"] as? [String] ?? [] {
            if worktreesByAgent[agentId] == nil { worktreesByAgent[agentId] = stdPath }
        }
    }

    var candidates: [String] = []
    for collision in collisions {
        let peers = (collision["repos"] as? [String] ?? []).map(radarCanonicalPath).filter { !$0.isEmpty }
        // Prefer linked worktrees over the primary watch directory so 1-click opens the agent checkout first.
        let ordered = peers.filter { $0 != canonicalWatchDir } + peers.filter { $0 == canonicalWatchDir }
        if let first = ordered.first { candidates.append(first) }
    }
    for row in attention {
        if let msg = row["message"] as? String, let agent = extractFailedIntegrationAgent(msg),
           let wtPath = worktreesByAgent[agent] {
            candidates.append(wtPath)
        } else if !canonicalWatchDir.isEmpty {
            candidates.append(canonicalWatchDir)
        }
    }

    var seen = Set<String>()
    var targets: [RadarBlockedTarget] = []
    for path in candidates {
        if seen.contains(path) { continue }
        seen.insert(path)
        let name = URL(fileURLWithPath: path).lastPathComponent
        targets.append(RadarBlockedTarget(name: name.isEmpty ? path : name, path: path))
        if targets.count >= 2 { break }
    }
    return targets
}
