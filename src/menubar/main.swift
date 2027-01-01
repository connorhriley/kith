import AppKit
import Foundation
import UserNotifications

struct RadarSnapshot {
    let coordination: [String: Any]
    let worktrees: [[String: Any]]
    let scanErrors: [[String: Any]]
    let ownershipAvailable: Bool
    let collisions: [[String: Any]]
    let recentEdits: [[String: Any]]
    let repos: [String]
    let clientIntegrations: [ClientIntegrationStatus]
    let existingWorkspaces: [String]
}

class KithMenuBarApp: NSObject, NSApplicationDelegate, NSMenuDelegate, UNUserNotificationCenterDelegate {
    var statusItem: NSStatusItem!
    var timer: Timer?
    var selection = RadarSelection()
    var watchDir: String { selection.path }
    var kithCliPath = ""
    var daemonSubscriber: DaemonSubscriber?
    var pollInFlight = false
    var repollRequested = false
    var debouncedPollWork: DispatchWorkItem?
    var menuIsOpen = false
    var pendingSnapshot: RadarSnapshot? = nil
    var pendingPollError: String? = nil
    var hasPolled = false
    var scanAvailable = false
    var consecutivePollFailures = 0
    var lastPollError: String? = nil
    var worktrees: [[String: Any]] = []
    var ownershipAvailable = false
    var coordination: [String: Any] = [:]
    var scanErrors: [[String: Any]] = []
    var cachedClientIntegrations: [ClientIntegrationStatus] = []
    var cachedExistingWorkspaces: [String] = []
    var recentWorkspaces: [String] = []
    var lastNotifiedConflictEventId: Int64 = 0
    var conflictNotificationsEnabled: Bool = true
    var agentNotificationsEnabled: Bool = true
    var instance: RadarInstance?
    let fleetHUD = FleetHUDPanelController()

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
        // The title is only "!" or a number, which says nothing when read aloud.
        button.setAccessibilityLabel("Kith")
        button.setAccessibilityValue(spokenStatus(count: count, warning: warning, tooltip: button.toolTip ?? ""))
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let args = CommandLine.arguments
        // LaunchAgent invokes: <menubar> <watchDir> <kithBin> --daemon [--ready]
        guard args.count >= 3 && args.count <= 5 else { exit(1) }
        let ackReady = args.last == "--ready"
        func acknowledge(_ state: String) {
            if ackReady { FileHandle.standardOutput.write(Data((state + "\n").utf8)) }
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
        fleetHUD.configure(socketPath: defaultDaemonSocketPath(), workspace: watchDir)
        fleetHUD.registerGlobalHotKey()
        recentWorkspaces = UserDefaults.standard.stringArray(forKey: "KithRecentWorkspaces") ?? []
        if UserDefaults.standard.object(forKey: "KithConflictNotifications") != nil {
            conflictNotificationsEnabled = UserDefaults.standard.bool(forKey: "KithConflictNotifications")
        }
        if UserDefaults.standard.object(forKey: "KithAgentNotifications") != nil {
            agentNotificationsEnabled = UserDefaults.standard.bool(forKey: "KithAgentNotifications")
        }
        registerWorkspace(watchDir)

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        updateStatusButton()

        buildMenu(collisions: [], recentEdits: [], repos: [], sessionItems: [])
        acknowledge("KITH_RADAR_STARTED")

        if isBundledApp {
            let center = UNUserNotificationCenter.current()
            center.delegate = self
            if conflictNotificationsEnabled || agentNotificationsEnabled {
                center.requestAuthorization(options: [.alert, .sound]) { _, _ in }
            }
            fleetHUD.notify = { [weak self] item, text in
                guard self?.agentNotificationsEnabled == true else { return }
                let content = UNMutableNotificationContent()
                content.title = item.title
                content.subtitle = item.repoName
                content.body = text
                content.sound = .default
                content.userInfo = ["fleetItem": item.id]
                center.add(UNNotificationRequest(identifier: "fleet-\(item.id)", content: content, trigger: nil), withCompletionHandler: nil)
            }
            fleetHUD.withdraw = { center.removeDeliveredNotifications(withIdentifiers: ["fleet-\($0)"]) }
            fleetHUD.startWatching()
        }

        let sub = DaemonSubscriber(socketPath: defaultDaemonSocketPath()) { [weak self] in
            DispatchQueue.main.async {
                self?.scheduleDebouncedPoll()
                self?.fleetHUD.coreChanged()
            }
        }
        daemonSubscriber = sub
        sub.start()
        timer = Timer.scheduledTimer(withTimeInterval: 30.0, repeats: true) { [weak self] _ in
            self?.pollRadar(force: true)
        }
        pollRadar(force: true)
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
        completionHandler([.banner, .list, .sound])
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let agent = response.notification.request.content.userInfo["fleetItem"] as? String
        DispatchQueue.main.async { [weak self] in
            if let agent = agent {
                self?.fleetHUD.show(agent)
            } else {
                self?.statusItem?.button?.performClick(nil)
            }
        }
        completionHandler()
    }

    func pollRadar(force: Bool = true) {
        if pollInFlight {
            if force { repollRequested = true }
            return
        }
        debouncedPollWork?.cancel()
        debouncedPollWork = nil
        let revision = selection.revision
        let directory = watchDir
        let savedRecent = recentWorkspaces
        pollInFlight = true
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .background).async { [weak self] in
            guard let self = self else { return }
            do {
                let json = try fetchDaemonRadarStatus(socketPath: sockPath, directory: directory, kithBinary: self.kithCliPath)
                let nextCoordination = json["coordination"] as? [String: Any] ?? [:]
                let nextRepos = json["repos"] as? [String] ?? []
                let knownWorkspaces = nextCoordination["knownWorkspaces"] as? [String] ?? []

                // Perform all filesystem reads & stat checks off the main thread.
                let integrations = inspectClientIntegrations()
                let fm = FileManager.default
                var seenWS = Set<String>()
                var existingWS: [String] = []
                for ws in (savedRecent + nextRepos + knownWorkspaces) {
                    let std = radarCanonicalPath(ws)
                    guard !std.isEmpty, seenWS.insert(std).inserted, fm.fileExists(atPath: std) else { continue }
                    existingWS.append(std)
                }

                let snap = RadarSnapshot(
                    coordination: nextCoordination,
                    worktrees: json["worktrees"] as? [[String: Any]] ?? [],
                    scanErrors: json["errors"] as? [[String: Any]] ?? [],
                    ownershipAvailable: json["ownershipComplete"] as? Bool == true,
                    collisions: json["collisions"] as? [[String: Any]] ?? [],
                    recentEdits: json["recentEdits"] as? [[String: Any]] ?? [],
                    repos: nextRepos,
                    clientIntegrations: integrations,
                    existingWorkspaces: existingWS
                )

                DispatchQueue.main.async {
                    self.pollInFlight = false
                    let shouldRepoll = self.repollRequested
                    self.repollRequested = false
                    guard self.selection.accepts(revision) else { self.pollRadar(force: true); return }

                    let nextAvailable = snap.ownershipAvailable && (snap.coordination["available"] as? Bool == true)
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

                    self.maybeNotifyConflict(from: snap.coordination)

                    if self.menuIsOpen {
                        self.pendingPollError = nil
                        self.pendingSnapshot = snap
                        if shouldRepoll { self.scheduleDebouncedPoll() }
                        return
                    }

                    self.applyPollSuccess(snap)
                    if shouldRepoll { self.scheduleDebouncedPoll() }
                }
            } catch {
                let isTimeout: Bool = {
                    if case RadarError.timeout = error { return true }
                    return false
                }()
                let reason = radarErrorSummary(error, timeoutSeconds: 8)
                let integrations = inspectClientIntegrations()
                DispatchQueue.main.async {
                    self.pollInFlight = false
                    let shouldRepoll = self.repollRequested
                    self.repollRequested = false
                    guard self.selection.accepts(revision) else { self.pollRadar(force: true); return }
                    self.cachedClientIntegrations = integrations
                    self.consecutivePollFailures += 1
                    self.lastPollError = reason
                    let wasHealthy = self.hasPolled && self.scanAvailable && self.ownershipAvailable && (self.coordination["available"] as? Bool == true)
                    let tolerance = isTimeout ? 3 : 2
                    if wasHealthy && self.consecutivePollFailures < tolerance {
                        if shouldRepoll { self.scheduleDebouncedPoll(delay: 0.5) }
                        return
                    }
                    if self.menuIsOpen {
                        self.pendingSnapshot = nil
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
        // Fallback when launched outside Kith.app: pass arguments via `on run argv` (never interpolated).
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        proc.arguments = notificationOsascriptArgs(title: title, body: body)
        try? proc.run()
    }

    private func applyPollSuccess(_ snap: RadarSnapshot) {
        self.hasPolled = true
        self.scanAvailable = true
        self.coordination = snap.coordination
        self.worktrees = snap.worktrees
        self.scanErrors = snap.scanErrors
        self.ownershipAvailable = snap.ownershipAvailable
        self.cachedClientIntegrations = snap.clientIntegrations
        self.cachedExistingWorkspaces = snap.existingWorkspaces
        self.updateUI(collisions: snap.collisions, recentEdits: snap.recentEdits, repos: snap.repos)
    }

    private func applyPollFailure(reason: String) {
        self.hasPolled = true
        self.scanAvailable = false
        self.worktrees = []
        self.scanErrors = []
        self.ownershipAvailable = false
        self.coordination = [:]
        self.updateStatusButton(warning: true, tooltip: "Kith: \(reason)")
        self.buildMenu(collisions: [], recentEdits: [], repos: [], sessionItems: [])
    }

    func menuWillOpen(_ menu: NSMenu) {
        menuIsOpen = true
    }

    func menuDidClose(_ menu: NSMenu) {
        menuIsOpen = false
        if let pending = pendingSnapshot {
            pendingSnapshot = nil
            applyPollSuccess(pending)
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
        buildMenu(collisions: collisions, recentEdits: recentEdits, repos: repos, sessionItems: sessionItems)
    }

    func buildMenu(collisions: [[String: Any]], recentEdits: [[String: Any]], repos: [String], sessionItems: [RadarSessionItem]) {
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

        func addClickableFileItem(relPath: String, fullPath: String, isLocked: Bool, in target: NSMenu) {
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
            _ = actionItem(
                "Write Handoff Note...",
                action: #selector(writeHandoffClicked(_:)),
                icon: makeSymbolIcon("square.and.pencil"),
                object: repoTarget ?? "",
                in: target
            )
            if !list.isEmpty { target.addItem(NSMenuItem.separator()) }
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

                let baseTitle = (repoTarget != nil || repoName.isEmpty) ? brand.displayName : "\(brand.displayName) in \(repoName)"
                let title = age.isEmpty ? baseTitle : "\(baseTitle), \(age)"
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
        let enforcement = coordination["enforcementMode"] as? String ?? "block"
        let daemonInfo = coordination["daemon"] as? [String: Any] ?? [:]
        let dirtyTotal = coordination["dirtyCount"] as? Int ?? 0
        let moduleOverlays = coordination["modules"] as? [[String: Any]] ?? []

        let stateByAgent = Dictionary(
            sessionItems.compactMap { $0.agentId.isEmpty ? nil : ($0.agentId, $0.state) },
            uniquingKeysWith: { first, _ in first }
        )
        let blockedSessions = sessionItems.filter { $0.state == .blocked }.count
        let blockedCount = max(blockedSessions, collisions.count)

        let moduleHeaderHint: (String, NSColor)? = {
            for mod in moduleOverlays {
                if let hint = mod["headerHint"] as? [String: Any],
                   let label = hint["label"] as? String, !label.isEmpty {
                    let tone = hint["tone"] as? String ?? ""
                    let col: NSColor = tone == "amber" ? .systemOrange : (tone == "red" ? .systemRed : (tone == "green" ? .systemGreen : .secondaryLabelColor))
                    return (label, col)
                }
            }
            return nil
        }()

        let (statusSubtitle, statusColor): (String, NSColor) = {
            if !hasPolled { return ("Checking...", .secondaryLabelColor) }
            if !available { return ("Offline", .systemOrange) }
            if blockedCount > 0 { return ("\(blockedCount) blocked", .systemRed) }
            if let mh = moduleHeaderHint { return mh }
            if !attention.isEmpty { return ("Attention", .systemOrange) }
            if enforcement == "off" { return ("Paused", .systemOrange) }
            let active = max(working.count, sessions)
            if enforcement == "warn" {
                return active > 0 ? ("\(active) active, warn only", .secondaryLabelColor) : ("Warn only", .secondaryLabelColor)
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
                        "\(filePath) (overlap)",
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
                    _ = actionItem(
                        "+\(collisions.count - 6) more overlaps (Open Status)",
                        action: #selector(openStatusInTerminalClicked),
                        icon: makeSymbolIcon("terminal")
                    )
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

            // 1b. Declarative Module Top Items (e.g. agents asking you something or ready to land).
            for mod in moduleOverlays {
                let topItems = mod["topItems"] as? [[String: Any]] ?? []
                if !topItems.isEmpty {
                    if addedTopSection { menu.addItem(NSMenuItem.separator()) }
                    sectionHeading("Needs Attention")
                    for item in topItems.prefix(6) {
                        addDeclarativeModuleItem(item, in: menu)
                    }
                    addedTopSection = true
                }
            }

            // 2. Active Sessions: show task/state subtitle directly on top-level rows.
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
                    let fallbackTitle = row["title"] as? String ?? ""
                    let lockedFiles = row["lockedFiles"] as? [String] ?? []
                    let lockRecords = row["lockRecords"] as? [[String: Any]] ?? []
                    let recentFiles = row["recentFiles"] as? [String] ?? []
                    let lastSeenMs = (row["lastSeenAt"] as? NSNumber)?.int64Value ?? 0
                    let relTime = radarRelativeTime(epochMs: lastSeenMs)
                    let derivedState = stateByAgent[agentId]

                    let baseLabel = repoName.isEmpty ? brand.displayName : "\(brand.displayName) in \(repoName)"
                    let title = lockedFiles.isEmpty ? baseLabel : "\(baseLabel) (\(lockedFiles.count))"

                    var rowSubParts: [String] = []
                    if let st = derivedState, st == .blocked { rowSubParts.append("Blocked") }
                    if !taskTitle.isEmpty {
                        rowSubParts.append(String(taskTitle.prefix(48)))
                    } else if !fallbackTitle.isEmpty {
                        rowSubParts.append(String(fallbackTitle.prefix(48)))
                    } else if !branch.isEmpty {
                        rowSubParts.append(branch)
                    }
                    let rowSubtitle = rowSubParts.isEmpty ? nil : rowSubParts.joined(separator: ", ")

                    let icon = ClientIconLibrary.shared.icon(for: brand, size: 16)
                    let detail = submenuItem(title, subtitle: rowSubtitle, icon: icon)

                    var metaParts: [String] = []
                    if let st = derivedState { metaParts.append(st.label) }
                    if !branch.isEmpty { metaParts.append(branch) }
                    if !relTime.isEmpty { metaParts.append("active \(relTime)") }
                    if pid > 0 { metaParts.append("PID \(pid)") }
                    if !metaParts.isEmpty {
                        infoRow(metaParts.joined(separator: ", "), color: .labelColor, in: detail)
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
                            addClickableFileItem(relPath: item.path, fullPath: fullPath, isLocked: item.locked, in: detail)
                        }
                        if fileItems.count > 10 {
                            infoRow("+\(fileItems.count - 10) more files", in: detail)
                        }
                    }

                    if !lockRecords.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        let unlockSub = submenuItem("Force Unlock Files", icon: makeSymbolIcon("lock.open"), in: detail)
                        _ = actionItem(
                            "Unlock All (\(lockRecords.count))...",
                            action: #selector(releaseAllSessionLocksClicked(_:)),
                            icon: makeSymbolIcon("lock.open", color: .systemOrange),
                            object: [checkout, agentId, "\(lockRecords.count)"],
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
                                "Force Unlock \(fname)...",
                                subtitle: (dir.isEmpty || dir == ".") ? nil : dir,
                                action: #selector(forceReleaseLockClicked(_:)),
                                icon: makeSymbolIcon("lock.slash", color: .systemOrange),
                                object: [lid, pat],
                                in: unlockSub
                            )
                        }
                    }

                    if !checkout.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        addOpenPathActions(checkout, in: detail)
                        _ = actionItem("Copy Session ID", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("number"), object: agentId, in: detail)
                        detail.addItem(NSMenuItem.separator())
                        _ = actionItem(
                            "Release Session...",
                            action: #selector(releaseSessionClicked(_:)),
                            icon: makeSymbolIcon("xmark.circle", color: .systemOrange),
                            object: [checkout, agentId, baseLabel],
                            in: detail
                        )
                    }
                }
                if working.count > 8 {
                    _ = actionItem(
                        "+\(working.count - 8) more sessions (Open Live Fleet)",
                        action: #selector(openLiveFleetClicked),
                        icon: makeSymbolIcon("terminal")
                    )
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

                    let sub = submenuItem(name, subtitle: subParts.joined(separator: ", "), icon: repoIcon, in: repoMenu)
                    infoRow("\(name) on \(branch) (\(mode) mode)", color: .labelColor, in: sub)
                    infoRow(repoPath, in: sub)

                    if !dirtyFiles.isEmpty {
                        sub.addItem(NSMenuItem.separator())
                        sectionHeading("Changed Files (\(dirtyCount))", in: sub)
                        for df in dirtyFiles.prefix(10) {
                            let rel = df["path"] as? String ?? ""
                            let full = (repoPath as NSString).appendingPathComponent(rel)
                            addClickableFileItem(relPath: rel, fullPath: full, isLocked: lockedSet.contains(rel), in: sub)
                        }
                        if dirtyCount > 10 {
                            infoRow("+\(dirtyCount - 10) more changed files", in: sub)
                        }
                    }

                    sub.addItem(NSMenuItem.separator())
                    if !repoLockRecords.isEmpty {
                        let locksSub = submenuItem("Active Locks (\(repoLockRecords.count))", icon: makeSymbolIcon("lock"), in: sub)
                        sectionHeading("Force Unlock (Confirms First)", in: locksSub)
                        for lr in repoLockRecords.prefix(15) {
                            let lid = lr["id"] as? String ?? ""
                            let pat = lr["pattern"] as? String ?? ""
                            let ownerC = lr["ownerClient"] as? String ?? ""
                            guard !lid.isEmpty && !pat.isEmpty else { continue }
                            let brand = KithClientBrand.resolve(client: ownerC)
                            let fname = URL(fileURLWithPath: pat).lastPathComponent
                            _ = actionItem(
                                "Force Unlock \(fname)...",
                                subtitle: "\(brand.displayName), \(pat)",
                                action: #selector(forceReleaseLockClicked(_:)),
                                icon: ClientIconLibrary.shared.icon(for: brand, size: 16),
                                object: [lid, pat],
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
                                "Remove Worktree...",
                                action: #selector(removeWorktreeClicked(_:)),
                                icon: makeSymbolIcon("trash", color: .systemOrange),
                                object: [repoPath, wtPath, wtBranch],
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

                    sub.addItem(NSMenuItem.separator())
                    addOpenPathActions(repoPath, includeFocus: true, in: sub)
                }
                if repoSummaries.count > 15 {
                    repoMenu.addItem(NSMenuItem.separator())
                    _ = actionItem(
                        "+\(repoSummaries.count - 15) more repos (Open Status in Terminal)",
                        action: #selector(openStatusInTerminalClicked),
                        icon: makeSymbolIcon("terminal"),
                        in: repoMenu
                    )
                }
            }

            // Surface active worktrees at top level (one submenu instead of four levels deep under Repositories).
            var activeWorktrees: [(repoName: String, repoPath: String, targetBranch: String, wtBranch: String, wtPath: String)] = []
            for r in repoSummaries {
                let rName = r["name"] as? String ?? "repo"
                let rPath = r["path"] as? String ?? ""
                let rBranch = r["branch"] as? String ?? "main"
                let wts = r["managedWorktrees"] as? [[String: Any]] ?? []
                for wt in wts {
                    let wtBranch = wt["branch"] as? String ?? "worktree"
                    let wtPath = wt["path"] as? String ?? ""
                    guard !wtPath.isEmpty else { continue }
                    activeWorktrees.append((rName, rPath, rBranch, wtBranch, wtPath))
                }
            }
            if !activeWorktrees.isEmpty {
                let topWtMenu = submenuItem("Worktrees (\(activeWorktrees.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for item in activeWorktrees.prefix(15) {
                    let subTitle = repoSummaries.count > 1 ? "\(item.repoName), \(item.wtPath)" : item.wtPath
                    let wtDetail = submenuItem(item.wtBranch, subtitle: subTitle, icon: makeSymbolIcon("folder"), in: topWtMenu)
                    addOpenPathActions(item.wtPath, in: wtDetail)
                    wtDetail.addItem(NSMenuItem.separator())
                    _ = actionItem(
                        "Integrate into \(item.targetBranch)",
                        action: #selector(integrateBranchClicked(_:)),
                        icon: makeSymbolIcon("arrow.triangle.merge"),
                        object: [item.repoPath, item.wtBranch],
                        in: wtDetail
                    )
                    _ = actionItem(
                        "Remove Worktree...",
                        action: #selector(removeWorktreeClicked(_:)),
                        icon: makeSymbolIcon("trash", color: .systemOrange),
                        object: [item.repoPath, item.wtPath, item.wtBranch],
                        in: wtDetail
                    )
                }
                if activeWorktrees.count > 15 {
                    topWtMenu.addItem(NSMenuItem.separator())
                    _ = actionItem(
                        "+\(activeWorktrees.count - 15) more worktrees (Open Status in Terminal)",
                        action: #selector(openStatusInTerminalClicked),
                        icon: makeSymbolIcon("terminal"),
                        in: topWtMenu
                    )
                }
            }

            let hoTitle = handoffs.isEmpty ? "Handoffs" : "Handoffs (\(handoffs.count))"
            let hoMenu = submenuItem(hoTitle, icon: makeSymbolIcon("note.text"))
            addHandoffMenuItems(handoffs, repoTarget: nil, in: hoMenu)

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

            // Declarative Module Submenus (e.g. Fleet > Open Fleet, Discovered Agents).
            for mod in moduleOverlays {
                let secTitle = mod["sectionTitle"] as? String ?? (mod["module"] as? String ?? "Module")
                let secItems = mod["sectionItems"] as? [[String: Any]] ?? []
                if !secItems.isEmpty {
                    let modSub = submenuItem(secTitle, icon: makeSymbolIcon("square.grid.2x2"))
                    for item in secItems {
                        addDeclarativeModuleItem(item, in: modSub)
                    }
                }
            }
        }

        if !available {
            menu.addItem(NSMenuItem.separator())
        }

        let wsMenu = submenuItem("Workspaces", icon: makeSymbolIcon("folder.badge.gearshape"))
        for std in cachedExistingWorkspaces {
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
        _ = actionItem("Open Fleet (⌘⇧K)", action: #selector(openFleetHUDClicked), icon: makeSymbolIcon("square.grid.2x2"))
        _ = actionItem("Live Fleet Terminal", action: #selector(openLiveFleetClicked), icon: makeSymbolIcon("terminal"))

        // Complete Kith Control Plane inside "Settings" submenu.
        let settings = submenuItem("Settings", icon: makeSymbolIcon("slider.horizontal.3"))
        if available {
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
        for st in cachedClientIntegrations {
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
        let agentItem = actionItem("Alert When an Agent Needs You", action: #selector(toggleAgentNotificationsClicked), icon: makeSymbolIcon("bell.badge"), in: settings)
        agentItem.state = agentNotificationsEnabled ? .on : .off

        let daemonSub = submenuItem("Daemon", icon: makeSymbolIcon("server.rack"), in: settings)
        let ver = daemonInfo["version"] as? String ?? "kithd"
        let dpid = (daemonInfo["pid"] as? NSNumber)?.intValue ?? 0
        let dbBytes = (daemonInfo["dbBytes"] as? NSNumber)?.int64Value ?? 0
        let startedMs = (daemonInfo["startedAt"] as? NSNumber)?.int64Value ?? 0
        let upStr = startedMs > 0 ? radarRelativeTime(epochMs: startedMs).replacingOccurrences(of: " ago", with: "") : ""
        if dpid > 0 {
            infoRow("kithd \(ver), PID \(dpid)", color: .labelColor, in: daemonSub)
            var statsParts: [String] = ["DB \(formatCompactBytes(dbBytes))"]
            if !upStr.isEmpty { statsParts.append("up \(upStr)") }
            infoRow(statsParts.joined(separator: ", "), in: daemonSub)
            daemonSub.addItem(NSMenuItem.separator())
        }
        _ = actionItem("Compact State (GC)", action: #selector(runGCClicked), icon: makeSymbolIcon("arrow.triangle.2.circlepath"), in: daemonSub)
        _ = actionItem("Restart Daemon", action: #selector(restartDaemonClicked), icon: makeSymbolIcon("power"), in: daemonSub)
        _ = actionItem("Copy Socket Path", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("doc.on.doc"), object: defaultDaemonSocketPath(), in: daemonSub)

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

    private func activateForModal() {
        if #available(macOS 14.0, *) {
            NSApplication.shared.activate()
        } else {
            NSApplication.shared.activate(ignoringOtherApps: true)
        }
    }

    private func confirmDestructive(title: String, message: String, confirmLabel: String) -> Bool {
        activateForModal()
        let alert = destructiveAlert(title: title, message: message, confirmLabel: confirmLabel)
        return alert.runModal() == .alertFirstButtonReturn
    }

    private func runBackgroundRPC(_ work: @escaping (String) -> (title: String, body: String)? ) {
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let notice = work(sockPath)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
                if let n = notice {
                    self?.postMacNotification(title: n.title, body: n.body)
                }
            }
        }
    }

    private func launchEditor(cliPath: String, appNameOrPath: String, target: String) {
        if !cliPath.isEmpty && FileManager.default.isExecutableFile(atPath: cliPath) {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: cliPath)
            proc.arguments = [target]
            try? proc.run()
            return
        }
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/open")
        proc.arguments = ["-a", appNameOrPath, target]
        try? proc.run()
    }

    private func runInTerminal(_ command: String) {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        proc.arguments = terminalOsascriptArgs(command: command)
        try? proc.run()
    }

    private func shellQuote(_ value: String) -> String {
        return "'" + value.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }

    private func cliInvocationPrefix() -> String {
        return shellQuote(kithCliPath)
    }

    private func showNotice(title: String, message: String) {
        activateForModal()
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.alertStyle = .informational
        alert.addButton(withTitle: "OK")
        alert.runModal()
    }

    @objc func setEnforcementClicked(_ sender: NSMenuItem) {
        guard let mode = sender.representedObject as? String else { return }
        runBackgroundRPC { sockPath in
            setDaemonEnforcement(socketPath: sockPath, mode: mode)
            return nil
        }
    }

    @objc func toggleAgentNotificationsClicked() {
        agentNotificationsEnabled.toggle()
        UserDefaults.standard.set(agentNotificationsEnabled, forKey: "KithAgentNotifications")
        if agentNotificationsEnabled && isBundledApp {
            UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
        }
        pollRadar(force: true)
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
        let lockId = pair[0], pattern = pair[1]
        guard confirmDestructive(
            title: "Force Unlock \(URL(fileURLWithPath: pattern).lastPathComponent)?",
            message: "This releases the exclusive lock on \(pattern) while the owning agent may still be editing it.",
            confirmLabel: "Force Unlock"
        ) else { return }
        runBackgroundRPC { sockPath in
            if forceReleaseDaemonLock(socketPath: sockPath, lockId: lockId) {
                return ("Lock released", pattern)
            }
            return nil
        }
    }

    @objc func releaseAllSessionLocksClicked(_ sender: NSMenuItem) {
        guard let parts = sender.representedObject as? [String], parts.count >= 2 else { return }
        let repoPath = parts[0], sessId = parts[1]
        let countDesc = parts.count >= 3 ? "\(parts[2]) lock(s)" : "all locks"
        guard confirmDestructive(
            title: "Unlock \(countDesc) for \(sessId)?",
            message: "Other agents will immediately be allowed to edit those files.",
            confirmLabel: "Unlock All"
        ) else { return }
        runBackgroundRPC { sockPath in
            if releaseAllSessionLocks(socketPath: sockPath, repoDir: repoPath, sessionId: sessId) {
                return ("Locks released", "Cleared \(countDesc) for \(sessId).")
            }
            return nil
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

        activateForModal()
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
            picker.setAccessibilityLabel("Repository")
            container.addSubview(picker)
            repoPicker = picker
            fieldY = 0
        }

        let scroll = NSScrollView(frame: NSRect(x: 0, y: fieldY, width: 320, height: 70))
        scroll.borderType = .bezelBorder
        scroll.hasVerticalScroller = true
        let textView = FormTextView(frame: NSRect(x: 0, y: 0, width: 316, height: 68))
        textView.setAccessibilityLabel("Handoff note")
        textView.font = NSFont.systemFont(ofSize: 12.5)
        textView.isRichText = false
        scroll.documentView = textView
        container.addSubview(scroll)

        attachForm(container, typing: textView, to: alert)
        guard alert.runModal() == .alertFirstButtonReturn else { return }

        let note = textView.string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !note.isEmpty else { return }
        let chosenRepo: String = {
            if let picker = repoPicker, picker.indexOfSelectedItem >= 0 && picker.indexOfSelectedItem < repoPaths.count {
                return repoPaths[picker.indexOfSelectedItem].path
            }
            return targetDefault
        }()
        runBackgroundRPC { sockPath in
            if writeDaemonHandoff(socketPath: sockPath, repoDir: chosenRepo, kind: "note", summary: note) {
                return ("Handoff saved", String(note.prefix(60)))
            }
            return nil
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
        guard let parts = sender.representedObject as? [String], parts.count >= 2 else { return }
        let repoPath = parts[0], wtPath = parts[1]
        let wtBranch = parts.count >= 3 ? parts[2] : URL(fileURLWithPath: wtPath).lastPathComponent
        guard confirmDestructive(
            title: "Remove worktree \(wtBranch)?",
            message: "Removes \(wtPath). Dirty or active-session worktrees are still protected.",
            confirmLabel: "Remove Worktree"
        ) else { return }
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let err = removeDaemonWorktree(socketPath: sockPath, repoDir: repoPath, path: wtPath)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
                if let err = err {
                    self?.showNotice(title: "Could not remove worktree", message: err)
                } else {
                    self?.postMacNotification(title: "Worktree removed", body: wtBranch)
                }
            }
        }
    }

    @objc func integrateBranchClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], branch = pair[1]
        let sockPath = defaultDaemonSocketPath()
        updateStatusButton(tooltip: "Kith: integrating \(branch)...")
        postMacNotification(title: "Integrating branch", body: "Merging \(branch) via staged verification...")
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
        runInTerminal("\(cliInvocationPrefix()) install \(shellQuote(watchDir))")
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
        let target = watchDir
        runBackgroundRPC { sockPath in
            if runDaemonGC(socketPath: sockPath, repoDir: target) {
                return ("Kith state compacted", "Expired leases pruned and database vacuumed.")
            }
            return nil
        }
    }

    @objc func setWorkflowModeClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], mode = pair[1]
        runBackgroundRPC { sockPath in
            setDaemonWorkflowMode(socketPath: sockPath, repoDir: repoPath, mode: mode)
            return nil
        }
    }

    @objc func releaseSessionClicked(_ sender: NSMenuItem) {
        guard let parts = sender.representedObject as? [String], parts.count >= 2 else { return }
        let repoPath = parts[0], sessId = parts[1]
        let label = parts.count >= 3 ? parts[2] : sessId
        guard confirmDestructive(
            title: "Release session \(label)?",
            message: "Clears session \(sessId) and releases all of its active file claims.",
            confirmLabel: "Release Session"
        ) else { return }
        runBackgroundRPC { sockPath in
            if clearDaemonSession(socketPath: sockPath, repoDir: repoPath, sessionId: sessId) {
                return ("Session released", "\(label) cleared.")
            }
            return nil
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
        launchEditor(cliPath: parts[1], appNameOrPath: parts[0], target: parts[2])
    }

    @objc func openInCursorClicked(_ sender: NSMenuItem) {
        let target = (sender.representedObject as? String) ?? watchDir
        launchEditor(cliPath: "/Applications/Cursor.app/Contents/Resources/app/bin/cursor", appNameOrPath: "Cursor", target: target)
    }

    @objc func switchWorkspaceClicked(_ sender: NSMenuItem) {
        guard let target = sender.representedObject as? String else { return }
        selectWorkspace(target)
    }

    @objc func chooseWorkspaceClicked() {
        activateForModal()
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
        pendingSnapshot = nil
        pendingPollError = nil
        ownershipAvailable = false
        coordination = [:]
        worktrees = []
        scanErrors = []
        updateStatusButton()
        buildMenu(collisions: [], recentEdits: [], repos: [], sessionItems: [])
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

    @objc func openFleetHUDClicked() {
        fleetHUD.configure(socketPath: defaultDaemonSocketPath(), workspace: watchDir)
        fleetHUD.show()
    }

    private func addDeclarativeModuleItem(_ item: [String: Any], in targetMenu: NSMenu) {
        let title = item["title"] as? String ?? "Action"
        let subtitle = item["subtitle"] as? String
        let brand = item["brand"] as? String ?? ""
        let symbol = item["symbol"] as? String ?? ""
        let tone = item["tone"] as? String ?? ""
        let children = item["children"] as? [[String: Any]] ?? []
        let actionObj = item["action"] as? [String: Any]

        let icon: NSImage? = {
            if !brand.isEmpty {
                return ClientIconLibrary.shared.icon(client: brand, size: 16)
            }
            if !symbol.isEmpty {
                let col: NSColor = tone == "amber" ? .systemOrange : (tone == "red" ? .systemRed : (tone == "green" ? .systemGreen : .labelColor))
                return makeSymbolIcon(symbol, color: col)
            }
            return nil
        }()

        if !children.isEmpty {
            let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            item.image = icon
            if let sub = subtitle, !sub.isEmpty {
                if #available(macOS 14.4, *) {
                    item.subtitle = sub
                } else {
                    item.title = "\(title) — \(sub)"
                }
            }
            let subMenu = NSMenu()
            item.submenu = subMenu
            targetMenu.addItem(item)
            for child in children {
                addDeclarativeModuleItem(child, in: subMenu)
            }
            return
        }
        let mi = NSMenuItem(title: title, action: actionObj != nil ? #selector(moduleActionClicked(_:)) : nil, keyEquivalent: "")
        mi.target = self
        mi.image = icon
        mi.representedObject = actionObj
        if let sub = subtitle, !sub.isEmpty {
            if #available(macOS 14.4, *) {
                mi.subtitle = sub
            } else {
                mi.title = "\(title) — \(sub)"
            }
        }
        if actionObj == nil { mi.isEnabled = false }
        targetMenu.addItem(mi)
    }

    @objc func moduleActionClicked(_ sender: NSMenuItem) {
        guard let act = sender.representedObject as? [String: Any],
              let kind = act["kind"] as? String else { return }
        switch kind {
        case "open_hud":
            openFleetHUDClicked()
        case "open_path":
            if let p = act["path"] as? String, !p.isEmpty {
                NSWorkspace.shared.selectFile(nil, inFileViewerRootedAtPath: p)
            }
        case "jump":
            if let target = act["target"] as? [String: Any] {
                let sock = defaultDaemonSocketPath()
                DispatchQueue.global(qos: .userInitiated).async {
                    _ = callModuleActionRPC(socketPath: sock, module: "fleet", action: "jump", payload: ["target": target], timeoutSec: 4)
                }
            }
        case "module_action":
            let mod = act["module"] as? String ?? "fleet"
            let actionName = act["action"] as? String ?? ""
            let payload = act["payload"] as? [String: Any] ?? [:]
            guard !actionName.isEmpty else { return }
            let sock = defaultDaemonSocketPath()
            DispatchQueue.global(qos: .userInitiated).async {
                let resp = callModuleActionRPC(socketPath: sock, module: mod, action: actionName, payload: payload, timeoutSec: 60)
                DispatchQueue.main.async {
                    let ok = resp?["ok"] as? Bool == true
                    let msg = (ok ? (resp?["message"] as? String) : (resp?["error"] as? String)) ?? actionName
                    self.postMacNotification(title: ok ? "Kith Fleet" : "Kith Fleet action failed", body: msg)
                    self.pollRadar(force: true)
                }
            }
        default:
            break
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        fleetHUD.teardown()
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
