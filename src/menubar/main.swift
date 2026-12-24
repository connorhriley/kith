import AppKit
import Foundation

class KithMenuBarApp: NSObject, NSApplicationDelegate, NSPopoverDelegate, KithPopoverActions {
    var statusItem: NSStatusItem!
    var popover: NSPopover!
    var popoverVC: KithPopoverViewController!
    var globalEventMonitor: Any?
    var localEventMonitor: Any?

    var timer: Timer?
    var selection = RadarSelection()
    var watchDir: String { selection.path }
    var kithCliPath = ""
    var kithScriptPath = ""
    var daemonSubscriber: DaemonSubscriber?
    var isDaemonMode: Bool { kithScriptPath == "--daemon" }
    var pollInFlight = false
    var hasPolled = false
    var scanAvailable = false
    var consecutivePollFailures = 0
    var lastPollError: String? = nil
    var lastStateFingerprint: String = ""
    var lastFullPollAt: Date = .distantPast
    var worktrees: [[String: Any]] = []
    var ownershipAvailable = false
    var coordination: [String: Any] = [:]
    var linkedContracts: [[String: Any]] = []
    var contractWarnings: [String] = []
    var scanErrors: [[String: Any]] = []
    var collisions: [[String: Any]] = []
    var recentEdits: [[String: Any]] = []
    var repos: [String] = []
    var recentWorkspaces: [String] = []
    var instance: RadarInstance?

    private lazy var statusBarIcon: NSImage = makeKithMarkImage(size: 16, template: true)

    func registerWorkspace(_ path: String) {
        let canonical = URL(fileURLWithPath: path).standardized.path
        recentWorkspaces.removeAll { $0 == canonical }
        recentWorkspaces.insert(canonical, at: 0)
        recentWorkspaces = Array(recentWorkspaces.prefix(10))
        UserDefaults.standard.set(recentWorkspaces, forKey: "KithRecentWorkspaces")
    }

    func updateStatusButton(count: Int = 0, warning: Bool = false, tooltip: String? = nil) {
        guard let button = statusItem.button else { return }
        button.image = statusBarIcon
        button.imagePosition = .imageLeading
        if warning {
            button.title = " !"
            button.toolTip = tooltip ?? "Kith: needs attention"
        } else if count > 0 {
            button.title = " \(count)"
            button.toolTip = tooltip ?? "Kith: \(count) active"
        } else {
            button.title = ""
            button.toolTip = tooltip ?? "Kith: watching \(URL(fileURLWithPath: watchDir).lastPathComponent)"
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let args = CommandLine.arguments
        guard args.count == 4 || args.count == 5 && args[4] == "--ready" else { exit(1) }
        func acknowledge(_ state: String) {
            if args.count == 5 { FileHandle.standardOutput.write(Data((state + "\n").utf8)) }
        }
        do {
            let lockPath = FileManager.default.temporaryDirectory.appendingPathComponent("kith-radar-\(getuid()).lock").path
            instance = try RadarInstance(path: lockPath)
            guard instance != nil else { acknowledge("KITH_RADAR_RUNNING"); exit(0) }
        } catch {
            FileHandle.standardError.write(Data("Could not acquire the private Radar instance lock.\n".utf8)); exit(1)
        }
        let executableName = URL(fileURLWithPath: args[0]).lastPathComponent
        if NSWorkspace.shared.runningApplications.contains(where: {
            guard $0.processIdentifier != getpid(),
                  $0.isFinishedLaunching,
                  !$0.isTerminated,
                  $0.executableURL?.lastPathComponent == executableName,
                  let launched = $0.launchDate else { return false }
            return Date().timeIntervalSince(launched) > 5.0
        }) { acknowledge("KITH_RADAR_RUNNING"); exit(0) }

        selection.select(args[1])
        kithCliPath = args[2]
        kithScriptPath = args[3]
        recentWorkspaces = UserDefaults.standard.stringArray(forKey: "KithRecentWorkspaces") ?? []
        registerWorkspace(watchDir)

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let button = statusItem.button {
            button.target = self
            button.action = #selector(statusItemClicked(_:))
            button.sendAction(on: [.leftMouseUp, .rightMouseUp])
        }
        updateStatusButton()

        popoverVC = KithPopoverViewController()
        popoverVC.actions = self
        popoverVC.onPreferredSizeChange = { [weak self] newSize in
            guard let self = self else { return }
            if self.popover.contentSize != newSize {
                self.popover.contentSize = newSize
            }
        }

        popover = NSPopover()
        popover.contentViewController = popoverVC
        popover.behavior = .transient
        popover.animates = true
        popover.delegate = self

        pushSnapshotToPopover()
        acknowledge("KITH_RADAR_STARTED")

        if isDaemonMode {
            let sub = DaemonSubscriber(socketPath: defaultDaemonSocketPath()) { [weak self] in
                DispatchQueue.main.async {
                    self?.pollRadar(force: true)
                }
            }
            daemonSubscriber = sub
            sub.start()
            // Gentle 30s safety refresh; live events arrive immediately via Unix socket push.
            timer = Timer.scheduledTimer(withTimeInterval: 30.0, repeats: true) { [weak self] _ in
                self?.pollRadar(force: true)
            }
            pollRadar(force: true)
        } else {
            timer = Timer.scheduledTimer(withTimeInterval: 3.0, repeats: true) { [weak self] _ in
                self?.pollRadar(force: false)
            }
            pollRadar(force: true)
        }
    }

    @objc private func statusItemClicked(_ sender: NSStatusBarButton) {
        if let event = NSApp.currentEvent,
           event.type == .rightMouseUp || event.modifierFlags.contains(.control) {
            closePopover()
            showQuickContextMenu(from: sender)
            return
        }
        if popover.isShown {
            closePopover()
        } else {
            openPopover(from: sender)
        }
    }

    private func openPopover(from button: NSStatusBarButton) {
        pushSnapshotToPopover()
        NSApplication.shared.activate(ignoringOtherApps: true)
        popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        popover.contentViewController?.view.window?.makeKey()
        startDismissMonitors()
        pollRadar(force: true)
    }

    private func closePopover() {
        stopDismissMonitors()
        if popover.isShown {
            popover.performClose(nil)
        }
    }

    func popoverDidClose(_ notification: Notification) {
        stopDismissMonitors()
    }

    private func startDismissMonitors() {
        stopDismissMonitors()
        globalEventMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
            self?.closePopover()
        }
        localEventMonitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
            guard let self = self, self.popover.isShown else { return event }
            if event.keyCode == 53 { // Escape
                self.closePopover()
                return nil
            }
            if event.modifierFlags.contains(.command), let chars = event.charactersIgnoringModifiers?.lowercased() {
                if chars == "r" {
                    self.pollRadar(force: true)
                    return nil
                }
                if chars == "q" {
                    NSApplication.shared.terminate(nil)
                    return nil
                }
            }
            return event
        }
    }

    private func stopDismissMonitors() {
        if let mon = globalEventMonitor {
            NSEvent.removeMonitor(mon)
            globalEventMonitor = nil
        }
        if let mon = localEventMonitor {
            NSEvent.removeMonitor(mon)
            localEventMonitor = nil
        }
    }

    private func showQuickContextMenu(from button: NSStatusBarButton) {
        let menu = NSMenu()
        menu.autoenablesItems = false
        let items: [(String, Selector, String, String)] = [
            ("Refresh", #selector(scanNowClicked), "r", "arrow.clockwise"),
            ("Open Live Fleet (kith top)", #selector(openLiveFleetClicked), "", "waveform.path.ecg"),
            ("Run Doctor", #selector(runDoctorInTerminalClicked), "", "stethoscope")
        ]
        for (title, sel, key, sym) in items {
            let item = NSMenuItem(title: title, action: sel, keyEquivalent: key)
            item.target = self
            item.image = makeSymbolIcon(sym, size: 12.5)
            menu.addItem(item)
        }
        menu.addItem(NSMenuItem.separator())
        let quit = NSMenuItem(title: "Quit Kith", action: #selector(quitClicked), keyEquivalent: "q")
        quit.target = self
        menu.addItem(quit)

        statusItem.menu = menu
        button.performClick(nil)
        statusItem.menu = nil
    }

    private func currentSnapshot() -> KithPopoverSnapshot {
        let available = scanAvailable && ownershipAvailable && coordination["available"] as? Bool == true
        let errText = (scanErrors.first?["message"] as? String)
            ?? (worktrees.first(where: { ($0["activity"] as? String) == "unknown" })?["detail"] as? String)
            ?? lastPollError
        return KithPopoverSnapshot(
            watchDir: watchDir,
            hasPolled: hasPolled,
            available: available,
            lastError: errText,
            coordination: coordination,
            worktrees: worktrees,
            collisions: collisions,
            recentEdits: recentEdits,
            repos: repos,
            recentWorkspaces: recentWorkspaces,
            isDaemonMode: isDaemonMode
        )
    }

    private func pushSnapshotToPopover() {
        popoverVC.update(snapshot: currentSnapshot())
    }

    private func statStamp(_ filePath: String) -> String {
        var info = stat()
        guard lstat(filePath, &info) == 0 else { return "-" }
        return "\(info.st_mtimespec.tv_sec).\(info.st_mtimespec.tv_nsec):\(info.st_size)"
    }

    private func computeStateFingerprint(for directory: String) -> String {
        let fm = FileManager.default
        let home = fm.homeDirectoryForCurrentUser.path
        var parts: [String] = [
            statStamp("\(home)/.local/share/kith/presence.db"),
            statStamp("\(home)/.local/share/kith/presence.db-wal")
        ]
        var roots = [directory]
        if let children = try? fm.contentsOfDirectory(atPath: directory) {
            for name in children.sorted() where !name.hasPrefix(".") && name != "node_modules" {
                let child = (directory as NSString).appendingPathComponent(name)
                if fm.fileExists(atPath: (child as NSString).appendingPathComponent(".git")) {
                    roots.append(child)
                }
            }
        }
        for root in roots.prefix(12) {
            let coord = (root as NSString).appendingPathComponent(".coord")
            let gitDir = (root as NSString).appendingPathComponent(".git")
            parts.append(statStamp((coord as NSString).appendingPathComponent("state.db")))
            parts.append(statStamp((coord as NSString).appendingPathComponent("state.db-wal")))
            parts.append(statStamp((gitDir as NSString).appendingPathComponent("HEAD")))
            parts.append(statStamp((gitDir as NSString).appendingPathComponent("index")))
        }
        return parts.joined(separator: "|")
    }

    func pollRadar(force: Bool = true) {
        guard !pollInFlight else { return }
        let revision = selection.revision, directory = watchDir
        if !isDaemonMode {
            let fingerprint = computeStateFingerprint(for: directory)
            let healthy = hasPolled && scanAvailable && ownershipAvailable && (coordination["available"] as? Bool == true)
            if !force && healthy && !popover.isShown {
                let elapsed = Date().timeIntervalSince(lastFullPollAt)
                if fingerprint == lastStateFingerprint && elapsed < 30.0 { return }
                if elapsed < 6.0 { return }
            }
            lastStateFingerprint = fingerprint
        }
        pollInFlight = true
        lastFullPollAt = Date()
        let daemonMode = isDaemonMode
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .background).async { [weak self] in
            guard let self = self else { return }
            do {
                let json: [String: Any]
                if daemonMode {
                    json = try fetchDaemonRadarStatus(socketPath: sockPath, directory: directory, kithBinary: self.kithCliPath)
                } else {
                    json = try runRadar(
                        executable: self.kithCliPath,
                        arguments: [self.kithScriptPath, "watch", directory, "--once", "--raw", "--include-presence"],
                        timeout: 20
                    )
                }
                DispatchQueue.main.async {
                    self.pollInFlight = false
                    guard self.selection.accepts(revision) else { self.pollRadar(force: true); return }
                    let nextCoordination = json["coordination"] as? [String: Any] ?? [:]
                    let nextWorktrees = json["worktrees"] as? [[String: Any]] ?? []
                    let nextLinkedContracts = json["linkedContracts"] as? [[String: Any]] ?? []
                    let nextContractWarnings = json["contractWarnings"] as? [String] ?? []
                    let nextScanErrors = json["errors"] as? [[String: Any]] ?? []
                    let nextOwnership = json["ownershipComplete"] as? Bool == true
                    let nextCollisions = json["collisions"] as? [[String: Any]] ?? []
                    let nextRecentEdits = json["recentEdits"] as? [[String: Any]] ?? []
                    let nextRepos = json["repos"] as? [String] ?? []

                    let nextAvailable = nextOwnership && (nextCoordination["available"] as? Bool == true)
                    let wasHealthy = self.hasPolled && self.scanAvailable && self.ownershipAvailable && (self.coordination["available"] as? Bool == true)
                    if !nextAvailable {
                        self.consecutivePollFailures += 1
                        if wasHealthy && self.consecutivePollFailures < 2 { return }
                    } else {
                        self.consecutivePollFailures = 0
                        self.lastPollError = nil
                    }

                    self.hasPolled = true
                    self.scanAvailable = true
                    self.coordination = nextCoordination
                    self.worktrees = nextWorktrees
                    self.linkedContracts = nextLinkedContracts
                    self.contractWarnings = nextContractWarnings
                    self.scanErrors = nextScanErrors
                    self.ownershipAvailable = nextOwnership
                    self.collisions = nextCollisions
                    self.recentEdits = nextRecentEdits
                    self.repos = nextRepos
                    self.refreshViews()
                }
            } catch {
                let reason = radarErrorSummary(error, timeoutSeconds: 20)
                DispatchQueue.main.async {
                    self.pollInFlight = false
                    guard self.selection.accepts(revision) else { self.pollRadar(force: true); return }
                    self.consecutivePollFailures += 1
                    self.lastPollError = reason
                    let wasHealthy = self.hasPolled && self.scanAvailable && self.ownershipAvailable && (self.coordination["available"] as? Bool == true)
                    if wasHealthy && self.consecutivePollFailures < 2 { return }
                    self.hasPolled = true
                    self.scanAvailable = false
                    self.worktrees = []
                    self.linkedContracts = []
                    self.contractWarnings = []
                    self.scanErrors = []
                    self.collisions = []
                    self.recentEdits = []
                    self.repos = []
                    self.ownershipAvailable = false
                    self.coordination = [:]
                    self.updateStatusButton(warning: true, tooltip: "Kith: \(reason)")
                    self.pushSnapshotToPopover()
                }
            }
        }
    }

    private func refreshViews() {
        let available = scanAvailable && ownershipAvailable && coordination["available"] as? Bool == true
        let attention = coordination["attention"] as? [[String: Any]] ?? []
        let sessions = coordination["sessions"] as? Int ?? 0
        let sessionItems = available
            ? deriveRadarSessions(
                coordination: coordination,
                worktrees: worktrees,
                collisions: collisions,
                recentEdits: recentEdits,
                watchDir: watchDir
            )
            : []
        let blockedSessions = sessionItems.filter { $0.state == .blocked }.count
        let readySessions = sessionItems.filter { $0.state == .ready }.count
        let workingSessions = sessionItems.filter { $0.state == .working }.count
        let hasWarning = !available || !attention.isEmpty || !collisions.isEmpty || blockedSessions > 0
        let activeCount = max(workingSessions + readySessions, sessions)
        let tooltip: String? = {
            if !available { return "Kith: status unavailable" }
            if blockedSessions > 0 { return "Kith: \(blockedSessions) blocked" }
            if !collisions.isEmpty { return "Kith: \(collisions.count) overlap\(collisions.count == 1 ? "" : "s")" }
            if !attention.isEmpty { return "Kith: needs attention" }
            if workingSessions > 0 { return "Kith: \(workingSessions) active" }
            if readySessions > 0 { return "Kith: \(readySessions) ready" }
            if sessions > 0 { return "Kith: \(sessions) active" }
            return nil
        }()
        updateStatusButton(count: activeCount, warning: hasWarning, tooltip: tooltip)
        pushSnapshotToPopover()
    }

    // MARK: - KithPopoverActions

    func popoverSelectWorkspace(_ path: String) {
        selectWorkspace(path)
    }

    func popoverChooseWorkspace() {
        closePopover()
        chooseWorkspaceClicked()
    }

    func popoverRefresh() {
        pollRadar(force: true)
    }

    func popoverOpenLiveFleet() {
        closePopover()
        openLiveFleetClicked()
    }

    func popoverOpenStatus() {
        closePopover()
        openStatusInTerminalClicked()
    }

    func popoverRunDoctor() {
        closePopover()
        runDoctorInTerminalClicked()
    }

    func popoverRunRepair() {
        closePopover()
        runRepairInTerminalClicked()
    }

    func popoverRunGC() {
        closePopover()
        runGCInTerminalClicked()
    }

    func popoverQuit() {
        NSApplication.shared.terminate(nil)
    }

    func popoverOpenPath(_ path: String, inEditor editor: InstalledEditor?) {
        closePopover()
        if let ed = editor {
            if let cli = ed.cliPath, FileManager.default.isExecutableFile(atPath: cli) {
                let proc = Process()
                proc.executableURL = URL(fileURLWithPath: cli)
                proc.arguments = [path]
                try? proc.run()
                return
            }
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/usr/bin/open")
            proc.arguments = ["-a", ed.appPath, path]
            try? proc.run()
            return
        }
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/open")
        proc.arguments = [path]
        try? proc.run()
    }

    func popoverOpenInTerminal(_ path: String) {
        closePopover()
        runInTerminal("cd \(shellQuote(path))")
    }

    func popoverRevealInFinder(_ path: String) {
        closePopover()
        NSWorkspace.shared.selectFile(nil, inFileViewerRootedAtPath: path)
    }

    func popoverCopyText(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    func popoverReleaseSession(repoPath: String, sessionId: String) {
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            clearDaemonSession(socketPath: sockPath, repoDir: repoPath, sessionId: sessionId)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
            }
        }
    }

    // MARK: - Helpers & Menu Actions

    private func runInTerminal(_ command: String) {
        let escaped = command.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
        let script = """
        tell application "Terminal"
            activate
            do script "\(escaped)"
        end tell
        """
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        proc.arguments = ["-e", script]
        try? proc.run()
    }

    private func shellQuote(_ value: String) -> String {
        return "'" + value.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }

    private func cliInvocationPrefix() -> String {
        if isDaemonMode { return shellQuote(kithCliPath) }
        return "\(shellQuote(kithCliPath)) \(shellQuote(kithScriptPath))"
    }

    @objc func openStatusInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) status --human")
    }

    @objc func openLiveFleetClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) top")
    }

    @objc func runGCInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) gc")
    }

    @objc func runDoctorInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) doctor --human")
    }

    @objc func runRepairInTerminalClicked() {
        if isDaemonMode {
            runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) doctor")
        } else {
            runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) repair --dry-run --human")
        }
    }

    @objc func chooseWorkspaceClicked() {
        NSApplication.shared.activate(ignoringOtherApps: true)
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.prompt = "Watch Workspace"
        if panel.runModal() == .OK, let url = panel.url {
            selectWorkspace(url.path)
        }
    }

    func selectWorkspace(_ path: String) {
        selection.select(path)
        registerWorkspace(watchDir)
        hasPolled = false
        scanAvailable = false
        consecutivePollFailures = 0
        lastPollError = nil
        lastStateFingerprint = ""
        lastFullPollAt = .distantPast
        ownershipAvailable = false
        coordination = [:]
        worktrees = []
        linkedContracts = []
        contractWarnings = []
        scanErrors = []
        collisions = []
        recentEdits = []
        repos = []
        updateStatusButton()
        pushSnapshotToPopover()
        pollRadar(force: true)
    }

    @objc func scanNowClicked() {
        pollRadar(force: true)
    }

    @objc func quitClicked() {
        NSApplication.shared.terminate(nil)
    }

    func applicationWillTerminate(_ notification: Notification) {
        stopDismissMonitors()
        daemonSubscriber?.stop()
        terminateActiveRadarChildren()
    }
}

signal(SIGTERM, SIG_IGN)
signal(SIGINT, SIG_IGN)
let termSource = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
termSource.setEventHandler {
    terminateActiveRadarChildren()
    NSApplication.shared.terminate(nil)
}
termSource.resume()
let intSource = DispatchSource.makeSignalSource(signal: SIGINT, queue: .main)
intSource.setEventHandler {
    terminateActiveRadarChildren()
    NSApplication.shared.terminate(nil)
}
intSource.resume()

let cliArgs = CommandLine.arguments
if cliArgs.count == 4 && cliArgs[1] == "--render-preview" {
    let focusDir = cliArgs[2]
    let outDir = cliArgs[3]
    let app = NSApplication.shared
    app.setActivationPolicy(.prohibited)
    do {
        try FileManager.default.createDirectory(atPath: outDir, withIntermediateDirectories: true)
        let json = try fetchDaemonRadarStatus(socketPath: defaultDaemonSocketPath(), directory: focusDir, kithBinary: "")
        let snap = KithPopoverSnapshot(
            watchDir: focusDir,
            hasPolled: true,
            available: true,
            lastError: nil,
            coordination: json["coordination"] as? [String: Any] ?? [:],
            worktrees: json["worktrees"] as? [[String: Any]] ?? [],
            collisions: json["collisions"] as? [[String: Any]] ?? [],
            recentEdits: json["recentEdits"] as? [[String: Any]] ?? [],
            repos: json["repos"] as? [String] ?? [],
            recentWorkspaces: [focusDir],
            isDaemonMode: true
        )

        func renderShot(name: String, appearanceName: NSAppearance.Name, tab: Int, expandRepo: String?, expandSession: Bool) throws {
            let vc = KithPopoverViewController()
            _ = vc.view
            vc.update(snapshot: snap)
            vc.setPreviewState(tab: tab, expandRepoName: expandRepo, expandFirstSession: expandSession)
            let size = vc.preferredSizeForCurrentContent()

            let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless], backing: .buffered, defer: false)
            win.appearance = NSAppearance(named: appearanceName)
            win.isOpaque = false
            win.backgroundColor = appearanceName == .darkAqua
                ? NSColor(srgbRed: 0.145, green: 0.149, blue: 0.161, alpha: 1.0)
                : NSColor(srgbRed: 0.96, green: 0.96, blue: 0.97, alpha: 1.0)
            vc.view.frame = NSRect(origin: .zero, size: size)
            vc.view.appearance = NSAppearance(named: appearanceName)
            win.contentView = vc.view
            vc.view.layoutSubtreeIfNeeded()

            guard let rep = NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: Int(size.width * 2),
                pixelsHigh: Int(size.height * 2),
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            ) else { return }
            rep.size = size
            vc.view.cacheDisplay(in: vc.view.bounds, to: rep)
            if let png = rep.representation(using: .png, properties: [:]) {
                try png.write(to: URL(fileURLWithPath: (outDir as NSString).appendingPathComponent(name)))
            }
        }

        try renderShot(name: "dark-default.png", appearanceName: .darkAqua, tab: 0, expandRepo: nil, expandSession: false)
        try renderShot(name: "dark-session-expanded.png", appearanceName: .darkAqua, tab: 0, expandRepo: nil, expandSession: true)
        try renderShot(name: "dark-repo-expanded.png", appearanceName: .darkAqua, tab: 0, expandRepo: "platform", expandSession: false)
        try renderShot(name: "dark-handoffs.png", appearanceName: .darkAqua, tab: 1, expandRepo: nil, expandSession: false)
        try renderShot(name: "light-default.png", appearanceName: .aqua, tab: 0, expandRepo: nil, expandSession: false)
        print("Rendered previews to \(outDir)")
        exit(0)
    } catch {
        FileHandle.standardError.write(Data("Preview render failed: \(error)\n".utf8))
        exit(1)
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let delegate = KithMenuBarApp()
app.delegate = delegate
app.run()
