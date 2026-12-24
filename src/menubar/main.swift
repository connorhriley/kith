import AppKit
import Foundation

class KithMenuBarApp: NSObject, NSApplicationDelegate, NSMenuDelegate {
    var statusItem: NSStatusItem!
    var timer: Timer?
    var selection = RadarSelection()
    var watchDir: String { selection.path }
    var kithCliPath = ""
    var kithScriptPath = ""
    var daemonSubscriber: DaemonSubscriber?
    var isDaemonMode: Bool { kithScriptPath == "--daemon" }
    var pollInFlight = false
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
    var instance: RadarInstance?

    private lazy var statusBarIcon: NSImage = makeKithMarkImage(size: 16, template: true)
    private lazy var brandBadgeIcon: NSImage = makeKithMarkImage(size: 16, template: false)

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
        updateStatusButton()

        buildMenu(collisions: [], recentEdits: [], repos: [])
        acknowledge("KITH_RADAR_STARTED")

        if isDaemonMode {
            let sub = DaemonSubscriber(socketPath: defaultDaemonSocketPath()) { [weak self] in
                DispatchQueue.main.async {
                    self?.pollRadar(force: true)
                }
            }
            daemonSubscriber = sub
            sub.start()
            // Gentle 30s safety refresh; live updates arrive immediately over kithd.sock.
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
                    if self.menuIsOpen {
                        self.pendingPollResult = nil
                        self.pendingPollError = reason
                        return
                    }
                    self.applyPollFailure(reason: reason)
                }
            }
        }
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
        let tooltip: String? = {
            if !available { return "Kith: status unavailable" }
            if blockedSessions > 0 { return "Kith: \(blockedSessions) blocked" }
            if !collisions.isEmpty { return "Kith: \(collisions.count) overlap\(collisions.count == 1 ? "" : "s")" }
            if !attention.isEmpty { return "Kith: needs attention" }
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

        func headerItem(_ title: String, subtitle: String, subtitleColor: NSColor, icon: NSImage) {
            let item = NSMenuItem()
            let container = NSView(frame: NSRect(x: 0, y: 0, width: 276, height: 32))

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
            let item = NSMenuItem()
            item.attributedTitle = NSAttributedString(
                string: title.uppercased(),
                attributes: [.font: NSFont.systemFont(ofSize: 10.5, weight: .semibold), .foregroundColor: NSColor.tertiaryLabelColor]
            )
            item.isEnabled = false
            target.addItem(item)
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

        func submenuItem(_ title: String, icon: NSImage? = nil, in target: NSMenu = menu) -> NSMenu {
            let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            item.image = icon
            let sub = NSMenu()
            sub.autoenablesItems = false
            item.submenu = sub
            target.addItem(item)
            return sub
        }

        func actionItem(_ title: String, action: Selector, key: String = "", icon: NSImage? = nil, object: Any? = nil, in target: NSMenu = menu) -> NSMenuItem {
            let item = NSMenuItem(title: title, action: action, keyEquivalent: key)
            item.target = self
            item.image = icon
            item.representedObject = object
            target.addItem(item)
            return item
        }

        func addOpenPathActions(_ targetPath: String, includeFocus: Bool = false, in target: NSMenu) {
            if installedEditors.isEmpty {
                _ = actionItem(
                    "Open in Cursor",
                    action: #selector(openInCursorClicked(_:)),
                    icon: ClientIconLibrary.shared.icon(for: .cursor, size: 16),
                    object: targetPath,
                    in: target
                )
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
            _ = actionItem(
                "Open in Terminal",
                action: #selector(openInTerminalClicked(_:)),
                icon: ClientIconLibrary.shared.icon(for: .terminal, size: 16),
                object: targetPath,
                in: target
            )
            _ = actionItem(
                "Reveal in Finder",
                action: #selector(openCheckoutClicked(_:)),
                icon: ClientIconLibrary.shared.icon(for: .finder, size: 16),
                object: targetPath,
                in: target
            )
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
            let shortDir: String = {
                if dirPart.isEmpty || dirPart == "." { return "" }
                if dirPart.count > 28 { return ".../" + dirPart.suffix(24) }
                return dirPart
            }()
            let prefix = (!isLocked && statusTag != nil) ? "\(statusTag == "??" ? "U" : statusTag!)  " : ""
            let label = shortDir.isEmpty ? "\(prefix)\(fileName)" : "\(prefix)\(fileName)  (\(shortDir))"
            let icon = isLocked ? makeSymbolIcon("lock.fill", size: 11.5) : makeSymbolIcon("doc.text", size: 12)
            let obj: Any = primaryEditor != nil
                ? [primaryEditor!.appPath, primaryEditor!.cliPath ?? "", fullPath]
                : fullPath
            let sel = primaryEditor != nil ? #selector(openInEditorClicked(_:)) : #selector(openInCursorClicked(_:))
            let item = actionItem(radarLabel(label), action: sel, icon: icon, object: obj, in: target)
            item.toolTip = "\(relPath)\nClick to open in \(primaryEditor?.name ?? "Cursor")"
        }

        let workspaceName = URL(fileURLWithPath: watchDir).lastPathComponent
        let available = scanAvailable && ownershipAvailable && coordination["available"] as? Bool == true
        let sessions = coordination["sessions"] as? Int ?? 0
        let attention = coordination["attention"] as? [[String: Any]] ?? []
        let working = coordination["working"] as? [[String: Any]] ?? []
        let repoSummaries = coordination["repoSummaries"] as? [[String: Any]] ?? []
        let handoffs = coordination["handoffs"] as? [[String: Any]] ?? []
        let locksCount = coordination["locksCount"] as? Int ?? 0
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
            let active = max(working.count, sessions)
            if active > 0 {
                if locksCount > 0 {
                    return ("\(active) active · \(locksCount) locks", .secondaryLabelColor)
                }
                return ("\(active) active", .secondaryLabelColor)
            }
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
            _ = actionItem("Run Doctor in Terminal", action: #selector(runDoctorInTerminalClicked), icon: makeSymbolIcon("stethoscope", color: .systemOrange))
            _ = actionItem("Run Repair in Terminal", action: #selector(runRepairInTerminalClicked), icon: makeSymbolIcon("wrench.and.screwdriver", color: .systemOrange))
        } else {
            var addedTopSection = false

            // 1. Blocked / Overlaps (only when real issues exist).
            if !collisions.isEmpty || !attention.isEmpty {
                let blockedItemCount = collisions.count + attention.count
                sectionHeading("Blocked (\(blockedItemCount))")

                for row in collisions.prefix(6) {
                    let filePath = row["filePath"] as? String ?? "Path unavailable"
                    let peers = row["repos"] as? [String] ?? []
                    let detail = submenuItem(
                        radarLabel("\(filePath) · Overlap"),
                        icon: makeSymbolIcon("exclamationmark.circle.fill", color: .systemRed)
                    )
                    infoRow("Different uncommitted copies across worktrees.", in: detail)
                    for peer in peers {
                        detail.addItem(NSMenuItem.separator())
                        infoRow(URL(fileURLWithPath: peer).lastPathComponent, color: .labelColor, in: detail)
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
                        radarLabel(msg),
                        icon: makeSymbolIcon("exclamationmark.triangle.fill", color: .systemOrange)
                    )
                    infoRow(next, in: detail)
                    infoRow(target, in: detail)
                    detail.addItem(NSMenuItem.separator())
                    addOpenPathActions(target, in: detail)
                }
                addedTopSection = true
            }

            // 2. Active Sessions with real client logos & clickable locked files inside submenu.
            if !working.isEmpty {
                if addedTopSection { menu.addItem(NSMenuItem.separator()) }
                sectionHeading("Sessions (\(working.count))")
                for row in working.prefix(8) {
                    let agentId = row["agentId"] as? String ?? "agent"
                    let clientRaw = row["client"] as? String ?? ""
                    let brand = KithClientBrand.resolve(client: clientRaw, agentId: agentId)
                    let repoName = row["repoName"] as? String ?? ""
                    let branch = row["branch"] as? String ?? ""
                    let checkout = row["checkout"] as? String ?? (row["repoRoot"] as? String ?? watchDir)
                    let taskTitle = row["taskTitle"] as? String ?? ""
                    let lockedFiles = row["lockedFiles"] as? [String] ?? []
                    let recentFiles = row["recentFiles"] as? [String] ?? []
                    let lastSeenMs = (row["lastSeenAt"] as? NSNumber)?.int64Value ?? 0
                    let relTime = radarRelativeTime(epochMs: lastSeenMs)

                    var rowLabel = brand.displayName
                    if !repoName.isEmpty { rowLabel += " · \(repoName)" }
                    if !taskTitle.isEmpty {
                        rowLabel += " (\(String(taskTitle.prefix(26))))"
                    } else if !lockedFiles.isEmpty {
                        rowLabel += " (\(lockedFiles.count) lock\(lockedFiles.count == 1 ? "" : "s"))"
                    } else if !recentFiles.isEmpty {
                        rowLabel += " (\(URL(fileURLWithPath: recentFiles[0]).lastPathComponent))"
                    }

                    let icon = ClientIconLibrary.shared.icon(for: brand, size: 16)
                    let detail = submenuItem(radarLabel(rowLabel), icon: icon)

                    var metaParts: [String] = []
                    if !branch.isEmpty { metaParts.append(branch) }
                    if !relTime.isEmpty { metaParts.append("active \(relTime)") }
                    if !metaParts.isEmpty {
                        infoRow(metaParts.joined(separator: " · "), color: .labelColor, in: detail)
                    }
                    if !taskTitle.isEmpty {
                        infoRow("Task: \(taskTitle)", in: detail)
                    }
                    infoRow(checkout, in: detail)

                    var fileItems: [(path: String, locked: Bool)] = []
                    var seen = Set<String>()
                    for f in lockedFiles where seen.insert(f).inserted { fileItems.append((f, true)) }
                    for f in recentFiles where seen.insert(f).inserted { fileItems.append((f, false)) }

                    if !fileItems.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        let headerTitle = lockedFiles.isEmpty
                            ? "Recent Files (\(fileItems.count))"
                            : "Locked Files (\(lockedFiles.count))"
                        sectionHeading(headerTitle, in: detail)
                        for item in fileItems.prefix(10) {
                            let fullPath = (checkout as NSString).appendingPathComponent(item.path)
                            addClickableFileItem(relPath: item.path, fullPath: fullPath, statusTag: nil, isLocked: item.locked, in: detail)
                        }
                        if fileItems.count > 10 {
                            infoRow("+\(fileItems.count - 10) more files", in: detail)
                        }
                    }

                    if !checkout.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        addOpenPathActions(checkout, in: detail)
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

            // 3. Clean top-level submenus (exact original rhythm: Repositories, Handoffs, Shared resources, Queued tasks).
            let queued = coordination["queued"] as? [[String: Any]] ?? []
            let using = coordination["using"] as? [[String: Any]] ?? []
            let hasSubmenus = !repoSummaries.isEmpty || !handoffs.isEmpty || !queued.isEmpty || !using.isEmpty || !worktrees.isEmpty

            if addedTopSection && hasSubmenus {
                menu.addItem(NSMenuItem.separator())
            }

            if !repoSummaries.isEmpty {
                let repoMenu = submenuItem("Repositories (\(repoSummaries.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for r in repoSummaries.prefix(15) {
                    let name = r["name"] as? String ?? "repo"
                    let repoPath = r["path"] as? String ?? ""
                    let branch = r["branch"] as? String ?? "main"
                    let dirtyCount = r["dirtyCount"] as? Int ?? 0
                    let locksCount = r["locksCount"] as? Int ?? 0
                    let sessionClients = r["sessionClients"] as? [String] ?? []
                    let dirtyFiles = r["dirtyFiles"] as? [[String: Any]] ?? []
                    let lockedSet = Set(r["lockedFiles"] as? [String] ?? [])

                    var meta: [String] = []
                    if locksCount > 0 { meta.append("\(locksCount) locked") }
                    if dirtyCount > 0 {
                        meta.append("\(dirtyCount) changed")
                    } else if sessionClients.isEmpty {
                        meta.append("clean")
                    }
                    let title = meta.isEmpty ? "\(name) · \(branch)" : "\(name) · \(branch)  (\(meta.joined(separator: ", ")))"

                    let repoIcon: NSImage? = {
                        if let firstClient = sessionClients.first {
                            return ClientIconLibrary.shared.icon(client: firstClient, size: 16)
                        }
                        return makeSymbolIcon(dirtyCount > 0 ? "folder.fill" : "folder", color: .secondaryLabelColor)
                    }()

                    let sub = submenuItem(radarLabel(title), icon: repoIcon, in: repoMenu)
                    infoRow("\(name) on \(branch)", color: .labelColor, in: sub)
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

                    sub.addItem(NSMenuItem.separator())
                    addOpenPathActions(repoPath, includeFocus: true, in: sub)
                }
            } else if !worktrees.isEmpty {
                let sub = submenuItem("Checkouts (\(worktrees.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for row in worktrees.prefix(20) {
                    let name = row["label"] as? String ?? "Checkout"
                    let p = row["path"] as? String ?? ""
                    let detail = submenuItem(radarLabel(name), icon: makeSymbolIcon("folder"), in: sub)
                    infoRow(p, in: detail)
                    if !p.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        addOpenPathActions(p, in: detail)
                    }
                }
            }

            if !handoffs.isEmpty {
                let hoMenu = submenuItem("Recent Handoffs (\(handoffs.count))", icon: makeSymbolIcon("note.text"))
                sectionHeading("Click to copy", in: hoMenu)
                for ho in handoffs.prefix(8) {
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

                    let prefix = repoName.isEmpty ? brand.displayName : "\(brand.displayName) · \(repoName)"
                    let snippet = String(cleanSummary.prefix(46)) + (cleanSummary.count > 46 ? "..." : "")
                    let label = age.isEmpty ? "\(prefix): \(snippet)" : "\(prefix): \(snippet)  (\(age))"
                    let item = actionItem(
                        radarLabel(label),
                        action: #selector(copyTextClicked(_:)),
                        icon: ClientIconLibrary.shared.icon(for: brand, size: 16),
                        object: rawSummary,
                        in: hoMenu
                    )
                    item.toolTip = rawSummary
                }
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

        menu.addItem(NSMenuItem.separator())

        let wsMenu = submenuItem("Workspaces", icon: makeSymbolIcon("folder.badge.gearshape"))
        var seenWS = Set<String>()
        for ws in (recentWorkspaces + repos) where FileManager.default.fileExists(atPath: ws) {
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
        _ = actionItem("Live Fleet (kith top)", action: #selector(openLiveFleetClicked), icon: ClientIconLibrary.shared.icon(for: .terminal, size: 16))
        if available {
            let tools = submenuItem("Tools", icon: makeSymbolIcon("wrench.and.screwdriver"))
            _ = actionItem("Open Status in Terminal", action: #selector(openStatusInTerminalClicked), icon: makeSymbolIcon("terminal"), in: tools)
            _ = actionItem("Run Doctor", action: #selector(runDoctorInTerminalClicked), icon: makeSymbolIcon("stethoscope"), in: tools)
            _ = actionItem("Compact State (kith gc)", action: #selector(runGCInTerminalClicked), icon: makeSymbolIcon("trash"), in: tools)
        }

        menu.addItem(NSMenuItem.separator())
        _ = actionItem("Refresh", action: #selector(scanNowClicked), key: "r")
        _ = actionItem("Quit Kith", action: #selector(quitClicked), key: "q")

        statusItem.menu = menu
    }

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

    @objc func releaseSessionClicked(_ sender: NSMenuItem) {
        guard let pair = sender.representedObject as? [String], pair.count == 2 else { return }
        let repoPath = pair[0], sessId = pair[1]
        let sockPath = defaultDaemonSocketPath()
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            clearDaemonSession(socketPath: sockPath, repoDir: repoPath, sessionId: sessId)
            DispatchQueue.main.async {
                self?.pollRadar(force: true)
            }
        }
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
