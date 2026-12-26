import AppKit
import Foundation
import UserNotifications

class KithMenuBarApp: NSObject, NSApplicationDelegate, NSMenuDelegate, UNUserNotificationCenterDelegate {
    var statusItem: NSStatusItem!
    var timer: Timer?
    var selection = RadarSelection()
    var watchDir: String { selection.path }
    var kithCliPath = ""
    var kithScriptPath = ""
    var daemonSubscriber: DaemonSubscriber?
    var isDaemonMode: Bool { kithScriptPath == "--daemon" }
    var pollInFlight = false
    var repollRequested = false
    var debouncedPollWork: DispatchWorkItem?
    var menuIsOpen = false
    var pendingPollResult: (
        coordination: [String: Any],
        worktrees: [[String: Any]],
        linkedContracts: [[String: Any]],
        contractWarnings: [String],
        scanErrors: [[String: Any]],
        ownershipAvailable: Bool,
        collisions: [[String: Any]],
        recentEdits: [[String: Any]],
        repos: [String]
    )? = nil
    var pendingPollError: String? = nil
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
    var recentWorkspaces: [String] = []
    var lastNotifiedConflictEventId: Int64 = 0
    var conflictNotificationsEnabled: Bool = true
    var instance: RadarInstance?

    private lazy var statusBarIcon: NSImage = makeKithMarkImage(size: 16, template: true)
    private lazy var brandBadgeIcon: NSImage = makeKithMarkImage(size: 16, template: false)
    private var isBundledApp: Bool {
        Bundle.main.bundleURL.pathExtension == "app" && Bundle.main.bundleIdentifier != nil
    }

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
        if UserDefaults.standard.object(forKey: "KithConflictNotifications") != nil {
            conflictNotificationsEnabled = UserDefaults.standard.bool(forKey: "KithConflictNotifications")
        }
        registerWorkspace(watchDir)

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        updateStatusButton()

        buildMenu(collisions: [], recentEdits: [], repos: [])
        acknowledge("KITH_RADAR_STARTED")

        if isBundledApp {
            let center = UNUserNotificationCenter.current()
            center.delegate = self
            if conflictNotificationsEnabled {
                center.requestAuthorization(options: [.alert, .sound]) { _, _ in }
            }
        }

        if isDaemonMode {
            let sub = DaemonSubscriber(socketPath: defaultDaemonSocketPath()) { [weak self] in
                DispatchQueue.main.async {
                    self?.scheduleDebouncedPoll()
                }
            }
            daemonSubscriber = sub
            sub.start()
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

    private func scheduleDebouncedPoll(delay: TimeInterval = 0.25) {
        debouncedPollWork?.cancel()
        let work = DispatchWorkItem { [weak self] in
            self?.debouncedPollWork = nil
            self?.pollRadar(force: true)
        }
        debouncedPollWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: work)
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        if #available(macOS 11.0, *) {
            completionHandler([.banner, .list, .sound])
        } else {
            completionHandler([.alert, .sound])
        }
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        DispatchQueue.main.async { [weak self] in
            self?.statusItem?.button?.performClick(nil)
        }
        completionHandler()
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
        if pollInFlight {
            if force { repollRequested = true }
            return
        }
        debouncedPollWork?.cancel()
        debouncedPollWork = nil
        let revision = selection.revision, directory = watchDir
        if !isDaemonMode {
            let fingerprint = computeStateFingerprint(for: directory)
            let healthy = hasPolled && scanAvailable && ownershipAvailable && (coordination["available"] as? Bool == true)
            if !force && healthy && !menuIsOpen {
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
                    let shouldRepoll = self.repollRequested
                    self.repollRequested = false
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
                        if wasHealthy && self.consecutivePollFailures < 2 {
                            if shouldRepoll { self.scheduleDebouncedPoll() }
                            return
                        }
                    } else {
                        self.consecutivePollFailures = 0
                        self.lastPollError = nil
                    }

                    self.maybeNotifyConflict(from: nextCoordination)

                    if self.menuIsOpen {
                        self.pendingPollError = nil
                        self.pendingPollResult = (
                            coordination: nextCoordination,
                            worktrees: nextWorktrees,
                            linkedContracts: nextLinkedContracts,
                            contractWarnings: nextContractWarnings,
                            scanErrors: nextScanErrors,
                            ownershipAvailable: nextOwnership,
                            collisions: nextCollisions,
                            recentEdits: nextRecentEdits,
                            repos: nextRepos
                        )
                        if shouldRepoll { self.scheduleDebouncedPoll() }
                        return
                    }

                    self.applyPollSuccess(
                        coordination: nextCoordination,
                        worktrees: nextWorktrees,
                        linkedContracts: nextLinkedContracts,
                        contractWarnings: nextContractWarnings,
                        scanErrors: nextScanErrors,
                        ownershipAvailable: nextOwnership,
                        collisions: nextCollisions,
                        recentEdits: nextRecentEdits,
                        repos: nextRepos
                    )
                    if shouldRepoll { self.scheduleDebouncedPoll() }
                }
            } catch {
                let isTimeout: Bool = {
                    if case RadarError.timeout = error { return true }
                    return false
                }()
                let reason = isTimeout && daemonMode
                    ? "Kith daemon is busy (status timed out after 8s)."
                    : radarErrorSummary(error, timeoutSeconds: daemonMode ? 8 : 20)
                DispatchQueue.main.async {
                    self.pollInFlight = false
                    let shouldRepoll = self.repollRequested
                    self.repollRequested = false
                    guard self.selection.accepts(revision) else { self.pollRadar(force: true); return }
                    self.consecutivePollFailures += 1
                    self.lastPollError = reason
                    let wasHealthy = self.hasPolled && self.scanAvailable && self.ownershipAvailable && (self.coordination["available"] as? Bool == true)
                    let tolerance = isTimeout ? 3 : 2
                    if wasHealthy && self.consecutivePollFailures < tolerance {
                        if shouldRepoll { self.scheduleDebouncedPoll(delay: 0.5) }
                        return
                    }
                    if self.menuIsOpen {
                        self.pendingPollResult = nil
                        self.pendingPollError = reason
                        if shouldRepoll { self.scheduleDebouncedPoll(delay: 0.5) }
                        return
                    }
                    self.applyPollFailure(reason: reason)
                    if shouldRepoll { self.scheduleDebouncedPoll(delay: 0.5) }
                }
            }
        }
    }

    private func maybeNotifyConflict(from nextCoord: [String: Any]) {
        let events = nextCoord["recentEvents"] as? [[String: Any]] ?? []
        let latestConflict = events.first(where: { ($0["eventType"] as? String) == "lock_conflict" })
        guard let ev = latestConflict, let evId = (ev["id"] as? NSNumber)?.int64Value else { return }
        if lastNotifiedConflictEventId == 0 {
            // Baseline existing history on startup without spamming old conflicts.
            lastNotifiedConflictEventId = evId
            return
        }
        guard evId > lastNotifiedConflictEventId else { return }
        lastNotifiedConflictEventId = evId
        guard conflictNotificationsEnabled else { return }
        let payload = ev["payload"] as? [String: Any] ?? [:]
        let fp = URL(fileURLWithPath: payload["filePath"] as? String ?? "file").lastPathComponent
        let repoName = ev["repoName"] as? String ?? "workspace"
        postMacNotification(title: "Kith blocked a conflict", body: "\(fp) in \(repoName) is locked by another agent.")
    }

    private func postMacNotification(title: String, body: String) {
        if isBundledApp {
            let center = UNUserNotificationCenter.current()
            let deliver = {
                let content = UNMutableNotificationContent()
                content.title = title
                content.body = body
                content.sound = .default
                let req = UNNotificationRequest(
                    identifier: "kith-\(UUID().uuidString)",
                    content: content,
                    trigger: nil
                )
                center.add(req, withCompletionHandler: nil)
            }
            center.getNotificationSettings { settings in
                switch settings.authorizationStatus {
                case .authorized, .provisional:
                    deliver()
                case .notDetermined:
                    center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
                        if granted { deliver() }
                    }
                default:
                    break
                }
            }
            return
        }
        // Fallback only when launched as a bare binary outside Kith.app.
        let escTitle = title.replacingOccurrences(of: "\"", with: "\\\"")
        let escBody = body.replacingOccurrences(of: "\"", with: "\\\"")
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        proc.arguments = ["-e", "display notification \"\(escBody)\" with title \"\(escTitle)\""]
        try? proc.run()
    }

    private func applyPollSuccess(
        coordination: [String: Any],
        worktrees: [[String: Any]],
        linkedContracts: [[String: Any]],
        contractWarnings: [String],
        scanErrors: [[String: Any]],
        ownershipAvailable: Bool,
        collisions: [[String: Any]],
        recentEdits: [[String: Any]],
        repos: [String]
    ) {
        self.hasPolled = true
        self.scanAvailable = true
        self.coordination = coordination
        self.worktrees = worktrees
        self.linkedContracts = linkedContracts
        self.contractWarnings = contractWarnings
        self.scanErrors = scanErrors
        self.ownershipAvailable = ownershipAvailable
        self.updateUI(collisions: collisions, recentEdits: recentEdits, repos: repos)
    }

    private func applyPollFailure(reason: String) {
        self.hasPolled = true
        self.scanAvailable = false
        self.worktrees = []
        self.linkedContracts = []
        self.contractWarnings = []
        self.scanErrors = []
        self.ownershipAvailable = false
        self.coordination = [:]
        self.updateStatusButton(warning: true, tooltip: "Kith: \(reason)")
        self.buildMenu(collisions: [], recentEdits: [], repos: [])
    }

    func menuWillOpen(_ menu: NSMenu) {
        menuIsOpen = true
    }

    func menuDidClose(_ menu: NSMenu) {
        menuIsOpen = false
        if let pending = pendingPollResult {
            pendingPollResult = nil
            applyPollSuccess(
                coordination: pending.coordination,
                worktrees: pending.worktrees,
                linkedContracts: pending.linkedContracts,
                contractWarnings: pending.contractWarnings,
                scanErrors: pending.scanErrors,
                ownershipAvailable: pending.ownershipAvailable,
                collisions: pending.collisions,
                recentEdits: pending.recentEdits,
                repos: pending.repos
            )
        } else if let reason = pendingPollError {
            pendingPollError = nil
            applyPollFailure(reason: reason)
        }
    }

    func updateUI(collisions: [[String: Any]], recentEdits: [[String: Any]], repos: [String]) {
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
        let enforcement = coordination["enforcementMode"] as? String ?? "block"
        let tooltip: String? = {
            if !available { return "Kith: status unavailable" }
            if blockedSessions > 0 { return "Kith: \(blockedSessions) blocked" }
            if !collisions.isEmpty { return "Kith: \(collisions.count) overlap\(collisions.count == 1 ? "" : "s")" }
            if !attention.isEmpty { return "Kith: needs attention" }
            if enforcement == "off" { return "Kith: enforcement paused" }
            if workingSessions > 0 { return "Kith: \(workingSessions) working" }
            if readySessions > 0 { return "Kith: \(readySessions) ready for review" }
            if sessions > 0 { return "Kith: \(sessions) active" }
            return nil
        }()
        updateStatusButton(count: activeCount, warning: hasWarning, tooltip: tooltip)
        buildMenu(collisions: collisions, recentEdits: recentEdits, repos: repos)
    }

    func buildMenu(collisions: [[String: Any]], recentEdits: [[String: Any]], repos: [String]) {
        let menu = NSMenu()
        menu.autoenablesItems = false
        menu.delegate = self

        let installedEditors = ClientIconLibrary.shared.installedEditors()
        let primaryEditor = installedEditors.first
        let secondaryEditor = installedEditors.count > 1 ? installedEditors[1] : nil

        func headerItem(_ title: String, subtitle: String, subtitleColor: NSColor, icon: NSImage) {
            let item = NSMenuItem()
            let container = NSView(frame: NSRect(x: 0, y: 0, width: 280, height: 32))

            let iconView = NSImageView(image: icon)
            iconView.translatesAutoresizingMaskIntoConstraints = false
            iconView.imageScaling = .scaleProportionallyUpOrDown

            let titleField = NSTextField(labelWithString: radarLabel(title))
            titleField.translatesAutoresizingMaskIntoConstraints = false
            titleField.font = NSFont.systemFont(ofSize: 13, weight: .semibold)
            titleField.textColor = NSColor.labelColor
            titleField.lineBreakMode = .byTruncatingTail

            let statusField = NSTextField(labelWithString: subtitle)
            statusField.translatesAutoresizingMaskIntoConstraints = false
            statusField.font = NSFont.monospacedDigitSystemFont(ofSize: 12, weight: .medium)
            statusField.textColor = subtitleColor
            statusField.alignment = .right
            statusField.setContentHuggingPriority(.required, for: .horizontal)
            statusField.setContentCompressionResistancePriority(.required, for: .horizontal)

            container.addSubview(iconView)
            container.addSubview(titleField)
            container.addSubview(statusField)

            NSLayoutConstraint.activate([
                iconView.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 14),
                iconView.centerYAnchor.constraint(equalTo: container.centerYAnchor),
                iconView.widthAnchor.constraint(equalToConstant: 16),
                iconView.heightAnchor.constraint(equalToConstant: 16),

                titleField.leadingAnchor.constraint(equalTo: iconView.trailingAnchor, constant: 8),
                titleField.centerYAnchor.constraint(equalTo: container.centerYAnchor),
                titleField.trailingAnchor.constraint(lessThanOrEqualTo: statusField.leadingAnchor, constant: -10),

                statusField.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -14),
                statusField.centerYAnchor.constraint(equalTo: container.centerYAnchor)
            ])

            item.view = container
            menu.addItem(item)
        }

        func sectionHeading(_ title: String, in target: NSMenu = menu) {
            if #available(macOS 14.0, *) {
                target.addItem(NSMenuItem.sectionHeader(title: title))
            } else {
                let item = NSMenuItem()
                item.attributedTitle = NSAttributedString(
                    string: title.uppercased(),
                    attributes: [.font: NSFont.systemFont(ofSize: 10.5, weight: .semibold), .foregroundColor: NSColor.tertiaryLabelColor]
                )
                item.isEnabled = false
                target.addItem(item)
            }
        }

        func infoRow(_ text: String, icon: NSImage? = nil, color: NSColor = .secondaryLabelColor, in target: NSMenu = menu) {
            let item = NSMenuItem(title: radarLabel(text), action: nil, keyEquivalent: "")
            item.toolTip = text
            item.attributedTitle = NSAttributedString(
                string: radarLabel(text),
                attributes: [.font: NSFont.menuFont(ofSize: 12.5), .foregroundColor: color]
            )
            item.image = icon
            item.isEnabled = false
            target.addItem(item)
        }

        func submenuItem(_ title: String, subtitle: String? = nil, icon: NSImage? = nil, in target: NSMenu = menu) -> NSMenu {
            let item = NSMenuItem(title: radarLabel(title), action: nil, keyEquivalent: "")
            item.image = icon
            if #available(macOS 14.4, *), let sub = subtitle, !sub.isEmpty {
                item.subtitle = radarLabel(sub)
            } else if let sub = subtitle, !sub.isEmpty {
                item.title = radarLabel("\(title)  (\(sub))")
            }
            let subMenu = NSMenu()
            subMenu.autoenablesItems = false
            item.submenu = subMenu
            target.addItem(item)
            return subMenu
        }

        func actionItem(_ title: String, subtitle: String? = nil, action: Selector, key: String = "", icon: NSImage? = nil, object: Any? = nil, in target: NSMenu = menu) -> NSMenuItem {
            let item = NSMenuItem(title: radarLabel(title), action: action, keyEquivalent: key)
            item.target = self
            item.image = icon
            item.representedObject = object
            if #available(macOS 14.4, *), let sub = subtitle, !sub.isEmpty {
                item.subtitle = radarLabel(sub)
            } else if let sub = subtitle, !sub.isEmpty {
                item.title = radarLabel("\(title)  (\(sub))")
            }
            target.addItem(item)
            return item
        }

        func addOpenPathActions(_ targetPath: String, includeFocus: Bool = false, in target: NSMenu) {
            if installedEditors.isEmpty {
                _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: ClientIconLibrary.shared.icon(for: .cursor, size: 16), object: targetPath, in: target)
            } else {
                for ed in installedEditors.prefix(3) {
                    _ = actionItem(
                        "Open in \(ed.name)",
                        action: #selector(openInEditorClicked(_:)),
                        icon: ClientIconLibrary.shared.icon(for: ed.brand, size: 16),
                        object: [ed.appPath, ed.cliPath ?? "", targetPath],
                        in: target
                    )
                }
            }
            _ = actionItem("Open in Terminal", action: #selector(openInTerminalClicked(_:)), icon: makeSymbolIcon("terminal"), object: targetPath, in: target)
            _ = actionItem("Reveal in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: targetPath, in: target)
            _ = actionItem("Copy Path", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("doc.on.doc"), object: targetPath, in: target)
            if includeFocus && radarCanonicalPath(targetPath) != radarCanonicalPath(watchDir) {
                target.addItem(NSMenuItem.separator())
                _ = actionItem("Focus This Repo", action: #selector(switchWorkspaceClicked(_:)), icon: makeSymbolIcon("scope"), object: targetPath, in: target)
            }
        }

        func addClickableFileItem(relPath: String, fullPath: String, statusTag: String?, isLocked: Bool, in target: NSMenu) {
            let trimmed = relPath.hasSuffix("/") ? String(relPath.dropLast()) : relPath
            let fileName = URL(fileURLWithPath: trimmed).lastPathComponent + (relPath.hasSuffix("/") ? "/" : "")
            let dirPart = (trimmed as NSString).deletingLastPathComponent
            let cleanDir = (dirPart.isEmpty || dirPart == ".") ? nil : dirPart
            let icon = isLocked ? makeSymbolIcon("lock.fill", size: 11.5) : makeSymbolIcon("doc.text", size: 12)
            let obj: Any = primaryEditor != nil
                ? [primaryEditor!.appPath, primaryEditor!.cliPath ?? "", fullPath]
                : fullPath
            let sel = primaryEditor != nil ? #selector(openInEditorClicked(_:)) : #selector(openInCursorClicked(_:))
            let item = actionItem(fileName, subtitle: cleanDir, action: sel, icon: icon, object: obj, in: target)
            var tip = "\(relPath)\nClick to open in \(primaryEditor?.name ?? "Cursor")"
            if let sec = secondaryEditor { tip += " (hold ⌥ for \(sec.name))" }
            item.toolTip = tip

            if let sec = secondaryEditor {
                let alt = NSMenuItem(
                    title: radarLabel("Open \(fileName) in \(sec.name)"),
                    action: #selector(openInEditorClicked(_:)),
                    keyEquivalent: ""
                )
                alt.target = self
                alt.isAlternate = true
                alt.keyEquivalentModifierMask = [.option]
                alt.image = ClientIconLibrary.shared.icon(for: sec.brand, size: 16)
                alt.representedObject = [sec.appPath, sec.cliPath ?? "", fullPath]
                if #available(macOS 14.4, *), let d = cleanDir {
                    alt.subtitle = radarLabel(d)
                }
                target.addItem(alt)
            }
        }

        func addHandoffMenuItems(_ list: [[String: Any]], repoTarget: String?, in target: NSMenu) {
            if isDaemonMode {
                _ = actionItem(
                    "Write Handoff Note...",
                    action: #selector(writeHandoffClicked(_:)),
                    icon: makeSymbolIcon("square.and.pencil"),
                    object: repoTarget ?? "",
                    in: target
                )
                if !list.isEmpty { target.addItem(NSMenuItem.separator()) }
            }
            if list.isEmpty {
                infoRow("No handoffs recorded yet.", in: target)
                return
            }
            sectionHeading("Click to Copy", in: target)
            for ho in list.prefix(8) {
                let rawSummary = ho["summary"] as? String ?? ""
                let cleanSummary: String = {
                    let single = rawSummary.replacingOccurrences(of: "\n", with: " ").trimmingCharacters(in: .whitespacesAndNewlines)
                    if let r = single.range(of: " The agent wrote no handoff note;") {
                        return String(single[..<r.lowerBound])
                    }
                    return single
                }()
                let repoName = ho["repoName"] as? String ?? ""
                let client = ho["client"] as? String
                let sessionId = ho["sessionId"] as? String
                let createdMs = (ho["createdAt"] as? NSNumber)?.int64Value ?? 0
                let age = radarRelativeTime(epochMs: createdMs)
                let brand = KithClientBrand.resolve(client: client, agentId: sessionId)

                let baseTitle = (repoTarget != nil || repoName.isEmpty) ? brand.displayName : "\(brand.displayName) · \(repoName)"
                let title = age.isEmpty ? baseTitle : "\(baseTitle) · \(age)"
                let snippet = String(cleanSummary.prefix(62)) + (cleanSummary.count > 62 ? "..." : "")
                let item = actionItem(
                    title,
                    subtitle: snippet,
                    action: #selector(copyTextClicked(_:)),
                    icon: ClientIconLibrary.shared.icon(for: brand, size: 16),
                    object: rawSummary,
                    in: target
                )
                item.toolTip = rawSummary
            }
        }

        let workspaceName = URL(fileURLWithPath: watchDir).lastPathComponent
        let available = scanAvailable && ownershipAvailable && coordination["available"] as? Bool == true
        let sessions = coordination["sessions"] as? Int ?? 0
        let attention = coordination["attention"] as? [[String: Any]] ?? []
        let working = coordination["working"] as? [[String: Any]] ?? []
        let repoSummaries = coordination["repoSummaries"] as? [[String: Any]] ?? []
        let handoffs = coordination["handoffs"] as? [[String: Any]] ?? []
        let recentEvents = coordination["recentEvents"] as? [[String: Any]] ?? []
        let knownWorkspaces = coordination["knownWorkspaces"] as? [String] ?? []
        let enforcement = coordination["enforcementMode"] as? String ?? "block"
        let daemonInfo = coordination["daemon"] as? [String: Any] ?? [:]
        let dirtyTotal = coordination["dirtyCount"] as? Int ?? 0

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
        let blockedCount = max(blockedSessions, collisions.count)

        let (statusSubtitle, statusColor): (String, NSColor) = {
            if !hasPolled { return ("Checking...", .secondaryLabelColor) }
            if !available { return ("Offline", .systemOrange) }
            if blockedCount > 0 { return ("\(blockedCount) blocked", .systemRed) }
            if !attention.isEmpty { return ("Attention", .systemOrange) }
            if enforcement == "off" { return ("Paused", .systemOrange) }
            let active = max(working.count, sessions)
            if enforcement == "warn" {
                return active > 0 ? ("\(active) active · warn", .secondaryLabelColor) : ("Warn only", .secondaryLabelColor)
            }
            if active > 0 { return ("\(active) active", .secondaryLabelColor) }
            if dirtyTotal > 0 { return ("\(dirtyTotal) changed", .secondaryLabelColor) }
            return ("Protected", .secondaryLabelColor)
        }()

        headerItem(workspaceName, subtitle: statusSubtitle, subtitleColor: statusColor, icon: brandBadgeIcon)
        menu.addItem(NSMenuItem.separator())

        if !hasPolled {
            infoRow("Scanning workspace...")
        } else if !available {
            let errText = (scanErrors.first?["message"] as? String)
                ?? (worktrees.first(where: { ($0["activity"] as? String) == "unknown" })?["detail"] as? String)
                ?? lastPollError
                ?? (attention.first?["message"] as? String)
                ?? "Status unavailable for this workspace."
            infoRow(errText, color: .labelColor)
            menu.addItem(NSMenuItem.separator())
            _ = actionItem("Restart Daemon", action: #selector(restartDaemonClicked), icon: makeSymbolIcon("arrow.clockwise"))
            _ = actionItem("Run Doctor in Terminal", action: #selector(runDoctorInTerminalClicked), icon: makeSymbolIcon("stethoscope", color: .systemOrange))
        } else {
            var addedTopSection = false

            // 1. Blocked / Overlaps (only when real issues exist).
            if !collisions.isEmpty || !attention.isEmpty {
                sectionHeading("Blocked")

                for row in collisions.prefix(6) {
                    let filePath = row["filePath"] as? String ?? "Path unavailable"
                    let peers = row["repos"] as? [String] ?? []
                    let detail = submenuItem(
                        "\(filePath) · Overlap",
                        subtitle: "Divergent copies across \(max(peers.count, 2)) worktrees",
                        icon: makeSymbolIcon("exclamationmark.circle.fill", color: .systemRed)
                    )
                    for (idx, peer) in peers.enumerated() {
                        if idx > 0 { detail.addItem(NSMenuItem.separator()) }
                        sectionHeading(URL(fileURLWithPath: peer).lastPathComponent, in: detail)
                        addOpenPathActions(peer, in: detail)
                    }
                }
                if collisions.count > 6 {
                    infoRow("+\(collisions.count - 6) more overlaps (run kith watch --once)")
                }

                for row in attention.prefix(4) {
                    let msg = row["message"] as? String ?? "Inspect saved work"
                    let next = row["nextStep"] as? String ?? "Run kith doctor"
                    let target = row["checkout"] as? String ?? watchDir
                    let detail = submenuItem(
                        msg,
                        subtitle: next,
                        icon: makeSymbolIcon("exclamationmark.triangle.fill", color: .systemOrange)
                    )
                    infoRow(target, in: detail)
                    detail.addItem(NSMenuItem.separator())
                    addOpenPathActions(target, in: detail)
                }
                addedTopSection = true
            }

            // 2. Active Sessions: crisp single-line top-level rows, deep control plane inside submenu.
            if !working.isEmpty {
                if addedTopSection { menu.addItem(NSMenuItem.separator()) }
                for row in working.prefix(8) {
                    let agentId = row["agentId"] as? String ?? "agent"
                    let clientRaw = row["client"] as? String ?? ""
                    let pid = (row["pid"] as? NSNumber)?.intValue ?? 0
                    let brand = KithClientBrand.resolve(client: clientRaw, agentId: agentId)
                    let repoName = row["repoName"] as? String ?? ""
                    let branch = row["branch"] as? String ?? ""
                    let checkout = row["checkout"] as? String ?? (row["repoRoot"] as? String ?? watchDir)
                    let taskTitle = row["taskTitle"] as? String ?? ""
                    let lockedFiles = row["lockedFiles"] as? [String] ?? []
                    let lockRecords = row["lockRecords"] as? [[String: Any]] ?? []
                    let recentFiles = row["recentFiles"] as? [String] ?? []
                    let lastSeenMs = (row["lastSeenAt"] as? NSNumber)?.int64Value ?? 0
                    let relTime = radarRelativeTime(epochMs: lastSeenMs)

                    let baseLabel = repoName.isEmpty ? brand.displayName : "\(brand.displayName) · \(repoName)"
                    let title = lockedFiles.isEmpty ? baseLabel : "\(baseLabel) (\(lockedFiles.count))"

                    let icon = ClientIconLibrary.shared.icon(for: brand, size: 16)
                    let detail = submenuItem(title, icon: icon)

                    var metaParts: [String] = []
                    if !branch.isEmpty { metaParts.append(branch) }
                    if !relTime.isEmpty { metaParts.append("active \(relTime)") }
                    if pid > 0 { metaParts.append("PID \(pid)") }
                    if !metaParts.isEmpty {
                        infoRow(metaParts.joined(separator: " · "), color: .labelColor, in: detail)
                    }
                    if !taskTitle.isEmpty { infoRow(taskTitle, in: detail) }
                    infoRow(checkout, in: detail)

                    var fileItems: [(path: String, locked: Bool)] = []
                    var seen = Set<String>()
                    for f in lockedFiles where seen.insert(f).inserted { fileItems.append((f, true)) }
                    for f in recentFiles where seen.insert(f).inserted { fileItems.append((f, false)) }

                    if !fileItems.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        sectionHeading(lockedFiles.isEmpty ? "Recent Files" : "Locked Files (\(lockedFiles.count))", in: detail)
                        for item in fileItems.prefix(10) {
                            let fullPath = (checkout as NSString).appendingPathComponent(item.path)
                            addClickableFileItem(relPath: item.path, fullPath: fullPath, statusTag: nil, isLocked: item.locked, in: detail)
                        }
                        if fileItems.count > 10 {
                            infoRow("+\(fileItems.count - 10) more files", in: detail)
                        }
                    }

                    if isDaemonMode && !lockRecords.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        let unlockSub = submenuItem("Unlock Files", icon: makeSymbolIcon("lock.open"), in: detail)
                        _ = actionItem(
                            "Unlock All (\(lockRecords.count))",
                            action: #selector(releaseAllSessionLocksClicked(_:)),
                            icon: makeSymbolIcon("lock.open"),
                            object: [checkout, agentId],
                            in: unlockSub
                        )
                        unlockSub.addItem(NSMenuItem.separator())
                        for lr in lockRecords.prefix(15) {
                            let lid = lr["id"] as? String ?? ""
                            let pat = lr["pattern"] as? String ?? ""
                            guard !lid.isEmpty && !pat.isEmpty else { continue }
                            let fname = URL(fileURLWithPath: pat).lastPathComponent
                            let dir = (pat as NSString).deletingLastPathComponent
                            _ = actionItem(
                                fname,
                                subtitle: (dir.isEmpty || dir == ".") ? nil : dir,
                                action: #selector(forceReleaseLockClicked(_:)),
                                icon: makeSymbolIcon("lock.slash"),
                                object: [checkout, lid],
                                in: unlockSub
                            )
                        }
                    }

                    if !checkout.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        addOpenPathActions(checkout, in: detail)
                        _ = actionItem("Copy Session ID", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("number"), object: agentId, in: detail)
                        if isDaemonMode {
                            detail.addItem(NSMenuItem.separator())
                            _ = actionItem(
                                "Release Session",
                                action: #selector(releaseSessionClicked(_:)),
                                icon: makeSymbolIcon("xmark.circle", color: .systemOrange),
                                object: [checkout, agentId],
                                in: detail
                            )
                        }
                    }
                }
                if working.count > 8 {
                    infoRow("+\(working.count - 8) more (open Live Fleet)")
                }
                addedTopSection = true
            }

            // 3. Clean native navigation & control-plane submenus.
            let queued = coordination["queued"] as? [[String: Any]] ?? []
            let using = coordination["using"] as? [[String: Any]] ?? []

            if addedTopSection {
                menu.addItem(NSMenuItem.separator())
            }

            if !repoSummaries.isEmpty {
                let repoMenu = submenuItem("Repositories (\(repoSummaries.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for r in repoSummaries.prefix(15) {
                    let name = r["name"] as? String ?? "repo"
                    let repoPath = r["path"] as? String ?? ""
                    let branch = r["branch"] as? String ?? "main"
                    let mode = r["workflowMode"] as? String ?? "main"
                    let dirtyCount = r["dirtyCount"] as? Int ?? 0
                    let locksCount = r["locksCount"] as? Int ?? 0
                    let sessionClients = r["sessionClients"] as? [String] ?? []
                    let dirtyFiles = r["dirtyFiles"] as? [[String: Any]] ?? []
                    let lockedSet = Set(r["lockedFiles"] as? [String] ?? [])
                    let repoLockRecords = r["lockRecords"] as? [[String: Any]] ?? []
                    let managedWTs = r["managedWorktrees"] as? [[String: Any]] ?? []
                    let repoHandoffs = r["handoffs"] as? [[String: Any]] ?? []

                    var subParts: [String] = [branch]
                    if locksCount > 0 { subParts.append("\(locksCount) locked") }
                    if dirtyCount > 0 {
                        subParts.append("\(dirtyCount) changed")
                    } else if sessionClients.isEmpty {
                        subParts.append("clean")
                    }

                    let repoIcon: NSImage? = {
                        if let firstClient = sessionClients.first {
                            return ClientIconLibrary.shared.icon(client: firstClient, size: 16)
                        }
                        return makeSymbolIcon(dirtyCount > 0 ? "folder.fill" : "folder", color: .secondaryLabelColor)
                    }()

                    let sub = submenuItem(name, subtitle: subParts.joined(separator: " · "), icon: repoIcon, in: repoMenu)
                    infoRow("\(name) · \(branch) (\(mode) mode)", color: .labelColor, in: sub)
                    infoRow(repoPath, in: sub)

                    if !dirtyFiles.isEmpty {
                        sub.addItem(NSMenuItem.separator())
                        sectionHeading("Changed Files (\(dirtyCount))", in: sub)
                        for df in dirtyFiles.prefix(10) {
                            let rel = df["path"] as? String ?? ""
                            let st = df["status"] as? String ?? "M"
                            let full = (repoPath as NSString).appendingPathComponent(rel)
                            addClickableFileItem(relPath: rel, fullPath: full, statusTag: st, isLocked: lockedSet.contains(rel), in: sub)
                        }
                        if dirtyCount > 10 {
                            infoRow("+\(dirtyCount - 10) more changed files", in: sub)
                        }
                    }

                    if isDaemonMode {
                        sub.addItem(NSMenuItem.separator())
                        if !repoLockRecords.isEmpty {
                            let locksSub = submenuItem("Active Locks (\(repoLockRecords.count))", icon: makeSymbolIcon("lock"), in: sub)
                            sectionHeading("Click to Force Unlock", in: locksSub)
                            for lr in repoLockRecords.prefix(15) {
                                let lid = lr["id"] as? String ?? ""
                                let pat = lr["pattern"] as? String ?? ""
                                let ownerC = lr["ownerClient"] as? String ?? ""
                                guard !lid.isEmpty && !pat.isEmpty else { continue }
                                let brand = KithClientBrand.resolve(client: ownerC)
                                let fname = URL(fileURLWithPath: pat).lastPathComponent
                                _ = actionItem(
                                    fname,
                                    subtitle: "\(brand.displayName) · \(pat)",
                                    action: #selector(forceReleaseLockClicked(_:)),
                                    icon: ClientIconLibrary.shared.icon(for: brand, size: 16),
                                    object: [repoPath, lid],
                                    in: locksSub
                                )
                            }
                        }

                        // Worktrees management (create, open, integrate, remove).
                        let wtTitle = managedWTs.isEmpty ? "Worktrees" : "Worktrees (\(managedWTs.count))"
                        let wtSub = submenuItem(wtTitle, icon: makeSymbolIcon("arrow.triangle.branch"), in: sub)
                        _ = actionItem(
                            "New Isolated Worktree",
                            action: #selector(createWorktreeClicked(_:)),
                            icon: makeSymbolIcon("plus.circle"),
                            object: repoPath,
                            in: wtSub
                        )
                        if !managedWTs.isEmpty {
                            wtSub.addItem(NSMenuItem.separator())
                            for wt in managedWTs {
                                let wtBranch = wt["branch"] as? String ?? "worktree"
                                let wtPath = wt["path"] as? String ?? ""
                                guard !wtPath.isEmpty else { continue }
                                let wtDetail = submenuItem(wtBranch, subtitle: wtPath, icon: makeSymbolIcon("folder"), in: wtSub)
                                addOpenPathActions(wtPath, in: wtDetail)
                                wtDetail.addItem(NSMenuItem.separator())
                                _ = actionItem(
                                    "Integrate into \(branch)",
                                    action: #selector(integrateBranchClicked(_:)),
                                    icon: makeSymbolIcon("arrow.triangle.merge"),
                                    object: [repoPath, wtBranch],
                                    in: wtDetail
                                )
                                _ = actionItem(
                                    "Remove Worktree",
                                    action: #selector(removeWorktreeClicked(_:)),
                                    icon: makeSymbolIcon("trash", color: .systemOrange),
                                    object: [repoPath, wtPath],
                                    in: wtDetail
                                )
                            }
                        }

                        let hoTitle = repoHandoffs.isEmpty ? "Handoffs" : "Handoffs (\(repoHandoffs.count))"
                        let repoHoSub = submenuItem(hoTitle, icon: makeSymbolIcon("note.text"), in: sub)
                        addHandoffMenuItems(repoHandoffs, repoTarget: repoPath, in: repoHoSub)

                        let modeSub = submenuItem("Workflow Mode", subtitle: mode == "worktrees" ? "Isolated Worktrees" : "Shared Main", icon: makeSymbolIcon("slider.horizontal.3"), in: sub)
                        let mainItem = actionItem("Shared Main Checkout (main)", action: #selector(setWorkflowModeClicked(_:)), object: [repoPath, "main"], in: modeSub)
                        mainItem.state = (mode == "main") ? .on : .off
                        let wtItem = actionItem("Isolated Worktrees (worktrees)", action: #selector(setWorkflowModeClicked(_:)), object: [repoPath, "worktrees"], in: modeSub)
                        wtItem.state = (mode == "worktrees") ? .on : .off

                        _ = actionItem("Run Collision Audit", action: #selector(runAuditClicked(_:)), icon: makeSymbolIcon("chart.bar.doc.horizontal"), object: repoPath, in: sub)
                    }

                    sub.addItem(NSMenuItem.separator())
                    addOpenPathActions(repoPath, includeFocus: true, in: sub)
                }
            } else if !worktrees.isEmpty {
                let sub = submenuItem("Checkouts (\(worktrees.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for row in worktrees.prefix(20) {
                    let name = row["label"] as? String ?? "Checkout"
                    let p = row["path"] as? String ?? ""
                    let detail = submenuItem(name, icon: makeSymbolIcon("folder"), in: sub)
                    infoRow(p, in: detail)
                    if !p.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        addOpenPathActions(p, in: detail)
                    }
                }
            }

            if !handoffs.isEmpty || isDaemonMode {
                let hoTitle = handoffs.isEmpty ? "Handoffs" : "Handoffs (\(handoffs.count))"
                let hoMenu = submenuItem(hoTitle, icon: makeSymbolIcon("note.text"))
                addHandoffMenuItems(handoffs, repoTarget: nil, in: hoMenu)
            }

            if isDaemonMode {
                let actTitle = recentEvents.isEmpty ? "Activity" : "Activity (\(recentEvents.count))"
                let actMenu = submenuItem(actTitle, icon: makeSymbolIcon("clock"))
                if recentEvents.isEmpty {
                    infoRow("No recent coordination events.", in: actMenu)
                } else {
                    for ev in recentEvents.prefix(14) {
                        let fmt = formatActivityEvent(ev)
                        let copyLine = fmt.subtitle.isEmpty ? fmt.title : "\(fmt.title) (\(fmt.subtitle))"
                        _ = actionItem(
                            fmt.title,
                            subtitle: fmt.subtitle.isEmpty ? nil : fmt.subtitle,
                            action: #selector(copyTextClicked(_:)),
                            icon: makeSymbolIcon(fmt.symbol),
                            object: copyLine,
                            in: actMenu
                        )
                    }
                }
                actMenu.addItem(NSMenuItem.separator())
                _ = actionItem("Open Event Stream in Terminal", action: #selector(openEventsInTerminalClicked), icon: makeSymbolIcon("terminal"), in: actMenu)
            }

            if !queued.isEmpty {
                let sub = submenuItem("Queued Tasks (\(queued.count))", icon: makeSymbolIcon("checklist"))
                for row in queued.prefix(12) {
                    infoRow(row["title"] as? String ?? "Task", in: sub)
                }
            }

            if !using.isEmpty {
                let sub = submenuItem("Shared Resources (\(using.count))", icon: makeSymbolIcon("network"))
                for row in using.prefix(12) {
                    infoRow("\(row["agentId"] ?? "Agent"): \(row["resource"] ?? "resource") (\(row["detail"] ?? "Reserved"))", in: sub)
                }
            }
        }

        if !available {
            menu.addItem(NSMenuItem.separator())
        }

        let wsMenu = submenuItem("Workspaces", icon: makeSymbolIcon("folder.badge.gearshape"))
        var seenWS = Set<String>()
        for ws in (recentWorkspaces + repos + knownWorkspaces) where FileManager.default.fileExists(atPath: ws) {
            let std = radarCanonicalPath(ws)
            if !seenWS.insert(std).inserted { continue }
            let name = URL(fileURLWithPath: std).lastPathComponent
            let item = actionItem(name, action: #selector(switchWorkspaceClicked(_:)), object: std, in: wsMenu)
            item.toolTip = std
            item.state = (std == radarCanonicalPath(watchDir)) ? .on : .off
        }
        wsMenu.addItem(NSMenuItem.separator())
        _ = actionItem("Choose Folder...", action: #selector(chooseWorkspaceClicked), icon: makeSymbolIcon("folder.badge.plus"), in: wsMenu)

        menu.addItem(NSMenuItem.separator())
        if installedEditors.isEmpty {
            _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: ClientIconLibrary.shared.icon(for: .cursor, size: 16), object: watchDir)
        } else {
            for ed in installedEditors.prefix(2) {
                _ = actionItem(
                    "Open in \(ed.name)",
                    action: #selector(openInEditorClicked(_:)),
                    icon: ClientIconLibrary.shared.icon(for: ed.brand, size: 16),
                    object: [ed.appPath, ed.cliPath ?? "", watchDir]
                )
            }
        }
        _ = actionItem("Live Fleet", action: #selector(openLiveFleetClicked), icon: makeSymbolIcon("terminal"))

        // Complete Kith Control Plane inside "Settings" submenu.
        let settings = submenuItem("Settings", icon: makeSymbolIcon("slider.horizontal.3"))
        if available && isDaemonMode {
            let enfLabel: String = {
                switch enforcement {
                case "warn": return "Warn Only"
                case "off": return "Paused"
                default: return "Block Conflicts"
                }
            }()
            let enfSub = submenuItem("Enforcement", subtitle: enfLabel, icon: makeSymbolIcon("shield"), in: settings)
            let blockItem = actionItem("Block Conflicts (Default)", action: #selector(setEnforcementClicked(_:)), object: "block", in: enfSub)
            blockItem.state = (enforcement == "block") ? .on : .off
            let warnItem = actionItem("Warn Only", action: #selector(setEnforcementClicked(_:)), object: "warn", in: enfSub)
            warnItem.state = (enforcement == "warn") ? .on : .off
            let offItem = actionItem("Paused (Off)", action: #selector(setEnforcementClicked(_:)), object: "off", in: enfSub)
            offItem.state = (enforcement == "off") ? .on : .off
        }

        let clientsSub = submenuItem("Clients & Hooks", icon: makeSymbolIcon("puzzlepiece.extension"), in: settings)
        for st in inspectClientIntegrations() {
            let item = NSMenuItem(title: st.name, action: nil, keyEquivalent: "")
            item.image = ClientIconLibrary.shared.icon(client: st.brandKey, size: 16)
            item.state = st.connected ? .on : .off
            if #available(macOS 14.4, *) {
                item.subtitle = st.detail
            } else {
                item.title = "\(st.name) (\(st.detail))"
            }
            item.isEnabled = false
            clientsSub.addItem(item)
        }
        clientsSub.addItem(NSMenuItem.separator())
        _ = actionItem("Sync / Repair Integrations", action: #selector(reinstallIntegrationsClicked), icon: makeSymbolIcon("arrow.triangle.2.circlepath"), in: clientsSub)
        _ = actionItem("Run Doctor", action: #selector(runDoctorInTerminalClicked), icon: makeSymbolIcon("stethoscope"), in: clientsSub)

        let notifyItem = actionItem("Alert on Conflicts", action: #selector(toggleConflictNotificationsClicked), icon: makeSymbolIcon("bell"), in: settings)
        notifyItem.state = conflictNotificationsEnabled ? .on : .off

        if isDaemonMode {
            let daemonSub = submenuItem("Daemon", icon: makeSymbolIcon("server.rack"), in: settings)
            let ver = daemonInfo["version"] as? String ?? "kithd"
            let dpid = (daemonInfo["pid"] as? NSNumber)?.intValue ?? 0
            let dbBytes = (daemonInfo["dbBytes"] as? NSNumber)?.int64Value ?? 0
            let startedMs = (daemonInfo["startedAt"] as? NSNumber)?.int64Value ?? 0
            let upStr = startedMs > 0 ? radarRelativeTime(epochMs: startedMs).replacingOccurrences(of: " ago", with: "") : ""
            if dpid > 0 {
                infoRow("kithd \(ver) · PID \(dpid)", color: .labelColor, in: daemonSub)
                var statsParts: [String] = ["DB \(formatCompactBytes(dbBytes))"]
                if !upStr.isEmpty { statsParts.append("up \(upStr)") }
                infoRow(statsParts.joined(separator: " · "), in: daemonSub)
                daemonSub.addItem(NSMenuItem.separator())
            }
            _ = actionItem("Compact State (GC)", action: #selector(runGCClicked), icon: makeSymbolIcon("arrow.triangle.2.circlepath"), in: daemonSub)
            _ = actionItem("Restart Daemon", action: #selector(restartDaemonClicked), icon: makeSymbolIcon("power"), in: daemonSub)
            _ = actionItem("Copy Socket Path", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("doc.on.doc"), object: defaultDaemonSocketPath(), in: daemonSub)
        }

        if available {
            settings.addItem(NSMenuItem.separator())
            _ = actionItem("Copy Workspace Brief", action: #selector(copyBriefClicked), icon: makeSymbolIcon("doc.on.clipboard"), in: settings)
            _ = actionItem("Open Status in Terminal", action: #selector(openStatusInTerminalClicked), icon: makeSymbolIcon("terminal"), in: settings)
            _ = actionItem("Run Workspace Audit", action: #selector(runAuditClicked(_:)), icon: makeSymbolIcon("chart.bar.doc.horizontal"), object: watchDir, in: settings)
        }

        menu.addItem(NSMenuItem.separator())
        _ = actionItem("Refresh", action: #selector(scanNowClicked), key: "r")
        _ = actionItem("Quit Kith", action: #selector(quitClicked), key: "q")

        statusItem.menu = menu
    }

    // MARK: - Actions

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

    private func showNotice(title: String, message: String) {
        NSApplication.shared.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.alertStyle = .informational
        alert.addButton(withTitle: "OK")
        alert.runModal()
    }

    @objc func setEnforcementClicked(_ sender: NSMenuItem) {
        guard let mode = sender.representedObject as? String else { return }
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            setDaemonEnforcement(socketPath: sockPath, mode: mode)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func toggleConflictNotificationsClicked() {
        conflictNotificationsEnabled.toggle()
        UserDefaults.standard.set(conflictNotificationsEnabled, forKey: "KithConflictNotifications")
        if conflictNotificationsEnabled && isBundledApp {
            UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
        }
        pollRadar(force: true)
    }

    @objc func forceReleaseLockClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], lockId = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            forceReleaseDaemonLock(socketPath: sockPath, repoDir: repoPath, lockId: lockId)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func releaseAllSessionLocksClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], sessId = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            releaseAllSessionLocks(socketPath: sockPath, repoDir: repoPath, sessionId: sessId)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func writeHandoffClicked(_ sender: NSMenuItem) {
        let fixedRepo = (sender.representedObject as? String) ?? ""
        let repoSummaries = coordination["repoSummaries"] as? [[String: Any]] ?? []
        let repoPaths: [(name: String, path: String)] = repoSummaries.compactMap {
            guard let p = $0["path"] as? String, !p.isEmpty else { return nil }
            return ($0["name"] as? String ?? URL(fileURLWithPath: p).lastPathComponent, p)
        }
        let targetDefault = !fixedRepo.isEmpty ? fixedRepo : (repoPaths.first?.path ?? watchDir)

        NSApplication.shared.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = "Write Handoff Note"
        alert.informativeText = "Saved directly to Kith so the next agent sees it on session start."
        alert.addButton(withTitle: "Save")
        alert.addButton(withTitle: "Cancel")

        let container = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: fixedRepo.isEmpty && repoPaths.count > 1 ? 104 : 74))
        var repoPicker: NSPopUpButton? = nil
        var fieldY: CGFloat = 0

        if fixedRepo.isEmpty && repoPaths.count > 1 {
            let picker = NSPopUpButton(frame: NSRect(x: 0, y: 78, width: 320, height: 24), pullsDown: false)
            for rp in repoPaths { picker.addItem(withTitle: rp.name) }
            container.addSubview(picker)
            repoPicker = picker
            fieldY = 0
        }

        let scroll = NSScrollView(frame: NSRect(x: 0, y: fieldY, width: 320, height: 70))
        scroll.borderType = .bezelBorder
        scroll.hasVerticalScroller = true
        let textView = NSTextView(frame: NSRect(x: 0, y: 0, width: 316, height: 68))
        textView.font = NSFont.systemFont(ofSize: 12.5)
        textView.isRichText = false
        scroll.documentView = textView
        container.addSubview(scroll)

        alert.accessoryView = container
        alert.window.initialFirstResponder = textView
        guard alert.runModal() == .alertFirstButtonReturn else { return }

        let note = textView.string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !note.isEmpty else { return }
        let chosenRepo: String = {
            if let picker = repoPicker, picker.indexOfSelectedItem >= 0 && picker.indexOfSelectedItem < repoPaths.count {
                return repoPaths[picker.indexOfSelectedItem].path
            }
            return targetDefault
        }()
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            _ = writeDaemonHandoff(socketPath: sockPath, repoDir: chosenRepo, kind: "note", summary: note)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func createWorktreeClicked(_ sender: NSMenuItem) {
        guard let repoPath = sender.representedObject as? String, !repoPath.isEmpty else { return }
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let res = createDaemonWorktree(socketPath: sockPath, repoDir: repoPath)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
                if let wtPath = res.path {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(wtPath, forType: .string)
                    self?.postMacNotification(title: "Worktree created", body: "\(URL(fileURLWithPath: wtPath).lastPathComponent) (path copied)")
                } else if let err = res.error {
                    self?.showNotice(title: "Could not create worktree", message: err)
                }
            }
        }
    }

    @objc func removeWorktreeClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], wtPath = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let err = removeDaemonWorktree(socketPath: sockPath, repoDir: repoPath, path: wtPath)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
                if let err = err {
                    self?.showNotice(title: "Could not remove worktree", message: err)
                }
            }
        }
    }

    @objc func integrateBranchClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], branch = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let res = integrateDaemonBranch(socketPath: sockPath, repoDir: repoPath, sourceBranch: branch)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
                if res.ok {
                    self?.postMacNotification(title: "Branch integrated", body: res.detail)
                } else {
                    self?.showNotice(title: "Integration failed", message: res.detail)
                }
            }
        }
    }

    @objc func reinstallIntegrationsClicked() {
        let target = watchDir
        runInTerminal("\(cliInvocationPrefix()) install \(shellQuote(target))")
    }

    @objc func restartDaemonClicked() {
        let uid = getuid()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/bin/launchctl")
            proc.arguments = ["kickstart", "-k", "gui/\(uid)/dev.kith.daemon"]
            try? proc.run()
            proc.waitUntilExit()
            Thread.sleep(forTimeInterval: 0.6)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func copyBriefClicked() {
        let brief = formatWorkspaceBriefMarkdown(watchDir: watchDir, coordination: coordination)
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(brief, forType: .string)
        postMacNotification(title: "Kith brief copied", body: "Ready to paste into your next session.")
    }

    @objc func openStatusInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) status --human")
    }

    @objc func openEventsInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) events --limit 30")
    }

    @objc func openLiveFleetClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) top")
    }

    @objc func runAuditClicked(_ sender: NSMenuItem) {
        let target = (sender.representedObject as? String) ?? watchDir
        runInTerminal("cd \(shellQuote(target)) && \(cliInvocationPrefix()) audit")
    }

    @objc func runGCClicked() {
        if isDaemonMode {
            let sockPath = defaultDaemonSocketPath()
            let target = watchDir
            DispatchQueue.global(qos: .userInitiated).async { [weak self] in
                runDaemonGC(socketPath: sockPath, repoDir: target)
                DispatchQueue.main.async {
                    self?.pollRadar(force: true)
                    self?.postMacNotification(title: "Kith state compacted", body: "Expired leases pruned and database vacuumed.")
                }
            }
        } else {
            runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) gc")
        }
    }

    @objc func setWorkflowModeClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], mode = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            setDaemonWorkflowMode(socketPath: sockPath, repoDir: repoPath, mode: mode)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func releaseSessionClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], sessId = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            clearDaemonSession(socketPath: sockPath, repoDir: repoPath, sessionId: sessId)
            DispatchQueue.main.async { self?.pollRadar(force: true) }
        }
    }

    @objc func runDoctorInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) doctor --human")
    }

    @objc func openInTerminalClicked(_ sender: NSMenuItem) {
        guard let target = sender.representedObject as? String else { return }
        runInTerminal("cd \(shellQuote(target))")
    }

    @objc func openInEditorClicked(_ sender: NSMenuItem) {
        guard let parts = sender.representedObject as? [String], parts.count == 3 else { return }
        let appPath = parts[0], cliPath = parts[1], target = parts[2]
        if !cliPath.isEmpty && FileManager.default.isExecutableFile(atPath: cliPath) {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: cliPath)
            proc.arguments = [target]
            try? proc.run()
            return
        }
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/open")
        proc.arguments = ["-a", appPath, target]
        try? proc.run()
    }

    @objc func openInCursorClicked(_ sender: NSMenuItem) {
        let target = (sender.representedObject as? String) ?? watchDir
        let cursorCli = "/Applications/Cursor.app/Contents/Resources/app/bin/cursor"
        if FileManager.default.isExecutableFile(atPath: cursorCli) {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: cursorCli)
            proc.arguments = [target]
            try? proc.run()
            return
        }
        let openProc = Process()
        openProc.executableURL = URL(fileURLWithPath: "/usr/bin/open")
        openProc.arguments = ["-a", "Cursor", target]
        try? openProc.run()
    }

    @objc func switchWorkspaceClicked(_ sender: NSMenuItem) {
        guard let target = sender.representedObject as? String else { return }
        selectWorkspace(target)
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
        pendingPollResult = nil
        pendingPollError = nil
        ownershipAvailable = false
        coordination = [:]
        worktrees = []
        linkedContracts = []
        contractWarnings = []
        scanErrors = []
        updateStatusButton()
        buildMenu(collisions: [], recentEdits: [], repos: [])
        pollRadar(force: true)
    }

    @objc func copyTextClicked(_ sender: NSMenuItem) {
        guard let text = sender.representedObject as? String else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    @objc func openCheckoutClicked(_ sender: NSMenuItem) {
        guard let path = sender.representedObject as? String else { return }
        NSWorkspace.shared.selectFile(nil, inFileViewerRootedAtPath: path)
    }

    @objc func scanNowClicked() {
        pollRadar(force: true)
    }

    @objc func quitClicked() {
        NSApplication.shared.terminate(nil)
    }

    func applicationWillTerminate(_ notification: Notification) {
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

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let delegate = KithMenuBarApp()
app.delegate = delegate
app.run()
