import AppKit
import Foundation

// Draws the official Kith folded-K mark from assets/brand/mark.svg (viewBox 0 0 100 100).
// Menu bar uses monochrome template mode (automatically adapts to macOS light/dark/selected menu bar);
// inside the dropdown, colored mode renders the brand emerald greens (#09624F and #22C55E).
func makeKithMarkImage(size: CGFloat, template: Bool) -> NSImage {
    let image = NSImage(size: NSSize(width: size, height: size), flipped: true) { rect in
        let s = min(rect.width, rect.height) / 100.0
        func pt(_ x: CGFloat, _ y: CGFloat) -> NSPoint {
            NSPoint(x: rect.minX + x * s, y: rect.minY + y * s)
        }
        func addQuad(_ path: NSBezierPath, from p0: NSPoint, control c: NSPoint, to p2: NSPoint) {
            let c1 = NSPoint(x: p0.x + (2.0 / 3.0) * (c.x - p0.x), y: p0.y + (2.0 / 3.0) * (c.y - p0.y))
            let c2 = NSPoint(x: p2.x + (2.0 / 3.0) * (c.x - p2.x), y: p2.y + (2.0 / 3.0) * (c.y - p2.y))
            path.curve(to: p2, controlPoint1: c1, controlPoint2: c2)
        }

        // Lower leg: M25 57 L49 33 L89 73 Q92 76 92 80 V96 Q92 100 88 100 H69 Q65 100 62 97 Z
        let lower = NSBezierPath()
        lower.move(to: pt(25, 57))
        lower.line(to: pt(49, 33))
        lower.line(to: pt(89, 73))
        addQuad(lower, from: pt(89, 73), control: pt(92, 76), to: pt(92, 80))
        lower.line(to: pt(92, 96))
        addQuad(lower, from: pt(92, 96), control: pt(92, 100), to: pt(88, 100))
        lower.line(to: pt(69, 100))
        addQuad(lower, from: pt(69, 100), control: pt(65, 100), to: pt(62, 97))
        lower.close()

        // Upper fold: M8 44 L58 1 Q59 0 63 0 H81 Q85 0 85 4 V18 Q85 21 82 24 L8 87 Q6 89 6 85 V49 Q6 46 8 44 Z
        let upper = NSBezierPath()
        upper.move(to: pt(8, 44))
        upper.line(to: pt(58, 1))
        addQuad(upper, from: pt(58, 1), control: pt(59, 0), to: pt(63, 0))
        upper.line(to: pt(81, 0))
        addQuad(upper, from: pt(81, 0), control: pt(85, 0), to: pt(85, 4))
        upper.line(to: pt(85, 18))
        addQuad(upper, from: pt(85, 18), control: pt(85, 21), to: pt(82, 24))
        upper.line(to: pt(8, 87))
        addQuad(upper, from: pt(8, 87), control: pt(6, 89), to: pt(6, 85))
        upper.line(to: pt(6, 49))
        addQuad(upper, from: pt(6, 49), control: pt(6, 46), to: pt(8, 44))
        upper.close()

        if template {
            NSColor.black.withAlphaComponent(0.55).setFill()
            lower.fill()
            NSColor.black.setFill()
            upper.fill()
        } else {
            NSColor(srgbRed: 9.0 / 255.0, green: 98.0 / 255.0, blue: 79.0 / 255.0, alpha: 1.0).setFill()
            lower.fill()
            NSColor(srgbRed: 34.0 / 255.0, green: 197.0 / 255.0, blue: 94.0 / 255.0, alpha: 1.0).setFill()
            upper.fill()
        }
        return true
    }
    image.isTemplate = template
    return image
}

func makeSymbolIcon(_ name: String, color: NSColor? = nil, size: CGFloat = 13.5) -> NSImage? {
    let config = NSImage.SymbolConfiguration(pointSize: size, weight: .medium)
    guard let base = NSImage(systemSymbolName: name, accessibilityDescription: nil)?
        .withSymbolConfiguration(config) else { return nil }
    if let tint = color {
        let tinted = NSImage(size: base.size, flipped: false) { rect in
            base.draw(in: rect)
            tint.set()
            rect.fill(using: .sourceAtop)
            return true
        }
        tinted.isTemplate = false
        return tinted
    }
    base.isTemplate = true
    return base
}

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
        // Older releases did not hold the instance lock. Leave an existing view
        // and its selected workspace alone during upgrade, too, without letting
        // concurrent startups misclassify a lock-loser that is still exiting.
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
            // Gentle 60s safety refresh only; real updates arrive instantly via socket push.
            timer = Timer.scheduledTimer(withTimeInterval: 60.0, repeats: true) { [weak self] _ in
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

    /// Cheap sub-millisecond fingerprint of coordination & Git index files so idle 3s ticks
    /// do not spawn a cold Node.js watch subprocess unless state actually changed.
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
                // When nothing changed on disk, back off to a 30s safety refresh.
                // Even when writers are active, pace cold Node spawns to at least 6s apart.
                if fingerprint == lastStateFingerprint && elapsed < 30.0 {
                    return
                }
                if elapsed < 6.0 {
                    return
                }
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
                        if wasHealthy && self.consecutivePollFailures < 2 {
                            return
                        }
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
                    if wasHealthy && self.consecutivePollFailures < 2 {
                        return
                    }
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
        self.updateUI(
            collisions: collisions,
            recentEdits: recentEdits,
            repos: repos
        )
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
            if workingSessions > 0 && readySessions > 0 {
                return "Kith: \(workingSessions) working, \(readySessions) ready"
            }
            if workingSessions > 0 { return "Kith: \(workingSessions) working" }
            if readySessions > 0 { return "Kith: \(readySessions) ready for review" }
            if sessions > 0 { return "Kith: \(sessions) idle" }
            return nil
        }()
        updateStatusButton(count: activeCount, warning: hasWarning, tooltip: tooltip)
        buildMenu(collisions: collisions, recentEdits: recentEdits, repos: repos)
    }

    func buildMenu(collisions: [[String: Any]], recentEdits: [[String: Any]], repos: [String]) {
        let menu = NSMenu()
        menu.autoenablesItems = false
        menu.delegate = self

        func headerItem(_ title: String, subtitle: String, subtitleColor: NSColor, icon: NSImage) {
            let item = NSMenuItem()
            let container = NSView(frame: NSRect(x: 0, y: 0, width: 268, height: 32))

            let iconView = NSImageView(image: icon)
            iconView.translatesAutoresizingMaskIntoConstraints = false
            iconView.imageScaling = .scaleProportionallyUpOrDown

            let titleField = NSTextField(labelWithString: radarLabel(title))
            titleField.translatesAutoresizingMaskIntoConstraints = false
            titleField.font = NSFont.systemFont(ofSize: 13, weight: .semibold)
            titleField.textColor = NSColor.labelColor
            titleField.lineBreakMode = NSLineBreakMode.byTruncatingTail

            let statusField = NSTextField(labelWithString: subtitle)
            statusField.translatesAutoresizingMaskIntoConstraints = false
            statusField.font = NSFont.systemFont(ofSize: 12, weight: .medium)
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

        func checkoutRow(_ row: [String: Any], in target: NSMenu) {
            let name = row["label"] as? String ?? "Checkout"
            let checkoutPath = row["path"] as? String ?? "Path unavailable"
            let activity = row["activity"] as? String ?? "unknown"
            let dirty = row["dirtyFiles"] as? Int
            let shared = row["sharedDirtyPaths"] as? Int ?? 0

            let icon: NSImage? = {
                switch activity {
                case "active": return makeSymbolIcon("bolt.circle.fill", color: .systemGreen)
                case "retained": return makeSymbolIcon("clock.arrow.circlepath", color: .systemOrange)
                case "unknown": return makeSymbolIcon("exclamationmark.triangle.fill", color: .systemYellow)
                default: return makeSymbolIcon("folder", color: .secondaryLabelColor)
                }
            }()

            var subtitleParts: [String] = []
            if let d = dirty, d > 0 { subtitleParts.append("\(d) changed") }
            if shared > 0 { subtitleParts.append("\(shared) shared") }
            let rowTitle = subtitleParts.isEmpty ? name : "\(name)  (\(subtitleParts.joined(separator: ", ")))"

            let detail = submenuItem(radarLabel(rowTitle), icon: icon, in: target)
            infoRow(worktreeActivity(activity), in: detail)
            infoRow(checkoutPath, in: detail)
            if let desc = row["detail"] as? String, !desc.isEmpty {
                infoRow(desc, in: detail)
            }
            if checkoutPath != "Path unavailable" {
                detail.addItem(NSMenuItem.separator())
                _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: checkoutPath, in: detail)
                _ = actionItem("Open in Terminal", action: #selector(openInTerminalClicked(_:)), icon: makeSymbolIcon("terminal"), object: checkoutPath, in: detail)
                _ = actionItem("Reveal in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: checkoutPath, in: detail)
                _ = actionItem("Copy Path", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("doc.on.doc"), object: checkoutPath, in: detail)
            }
        }

        let workspaceName = URL(fileURLWithPath: watchDir).lastPathComponent
        let available = scanAvailable && ownershipAvailable && coordination["available"] as? Bool == true
        let sessions = coordination["sessions"] as? Int ?? 0
        let attention = coordination["attention"] as? [[String: Any]] ?? []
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
        let idleSessions = sessionItems.filter { $0.state == .idle }.count
        let blockedCount = max(blockedSessions, collisions.count)

        let (statusSubtitle, statusColor): (String, NSColor) = {
            if !hasPolled { return ("Checking...", .secondaryLabelColor) }
            if !available { return ("Needs attention", .systemOrange) }
            if blockedCount > 0 { return ("\(blockedCount) blocked", .systemRed) }
            if !attention.isEmpty { return ("Needs attention", .systemOrange) }
            if workingSessions > 0 && readySessions > 0 {
                return ("\(workingSessions) working, \(readySessions) ready", .systemGreen)
            }
            if workingSessions > 0 { return ("\(workingSessions) working", .systemGreen) }
            if readySessions > 0 { return ("\(readySessions) ready for review", .systemGreen) }
            if idleSessions > 0 || sessions > 0 {
                return ("\(max(idleSessions, sessions)) idle", .secondaryLabelColor)
            }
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

            if !collisions.isEmpty || !attention.isEmpty {
                let blockedTargets = deriveBlockedTargets(
                    collisions: collisions,
                    attention: attention,
                    worktrees: worktrees,
                    watchDir: watchDir
                )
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
                    if !peers.isEmpty { detail.addItem(NSMenuItem.separator()) }
                    for peer in peers {
                        let peerName = URL(fileURLWithPath: peer).lastPathComponent
                        _ = actionItem("Open \(peerName) in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: peer, in: detail)
                        _ = actionItem("Reveal \(peerName) in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: peer, in: detail)
                    }
                }
                if collisions.count > 6 {
                    infoRow("+\(collisions.count - 6) more overlaps (run kith watch --once)")
                }

                var worktreesByAgent: [String: String] = [:]
                for wt in worktrees {
                    if let path = wt["path"] as? String, !path.isEmpty {
                        for agentId in wt["agentIds"] as? [String] ?? [] {
                            if worktreesByAgent[agentId] == nil { worktreesByAgent[agentId] = path }
                        }
                    }
                }
                for row in attention.prefix(4) {
                    let msg = row["message"] as? String ?? "Inspect saved work"
                    let next = row["nextStep"] as? String ?? "Run kith recover"
                    let agentTarget = extractFailedIntegrationAgent(msg).flatMap { worktreesByAgent[$0] } ?? watchDir
                    let detail = submenuItem(
                        radarLabel(msg),
                        icon: makeSymbolIcon("exclamationmark.triangle.fill", color: .systemOrange)
                    )
                    infoRow(next, in: detail)
                    infoRow(agentTarget, in: detail)
                    detail.addItem(NSMenuItem.separator())
                    _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: agentTarget, in: detail)
                    _ = actionItem("Reveal in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: agentTarget, in: detail)
                }

                for target in blockedTargets {
                    _ = actionItem("Open \(target.name) in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: target.path)
                    _ = actionItem("Reveal \(target.name) in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: target.path)
                }
                addedTopSection = true
            }

            if !sessionItems.isEmpty {
                if addedTopSection { menu.addItem(NSMenuItem.separator()) }
                sectionHeading("Sessions (\(sessionItems.count))")
                for session in sessionItems.prefix(8) {
                    let (icon, stateColor): (NSImage?, NSColor) = {
                        switch session.state {
                        case .blocked:
                            return (makeSymbolIcon("exclamationmark.circle.fill", color: .systemRed), .systemRed)
                        case .ready:
                            return (makeSymbolIcon("checkmark.circle.fill", color: .systemGreen), .systemGreen)
                        case .working:
                            return (makeSymbolIcon("bolt.circle.fill", color: .systemBlue), .systemBlue)
                        case .idle:
                            return (makeSymbolIcon("pause.circle", color: .secondaryLabelColor), .secondaryLabelColor)
                        }
                    }()
                    let detail = submenuItem(
                        radarLabel("\(session.title) · \(session.state.label)"),
                        icon: icon
                    )
                    infoRow(session.state.label, color: stateColor, in: detail)
                    infoRow(session.detail, in: detail)
                    infoRow(session.checkoutPath, in: detail)
                    if !session.checkoutPath.isEmpty {
                        detail.addItem(NSMenuItem.separator())
                        _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: session.checkoutPath, in: detail)
                        _ = actionItem("Open in Terminal", action: #selector(openInTerminalClicked(_:)), icon: makeSymbolIcon("terminal"), object: session.checkoutPath, in: detail)
                        _ = actionItem("Reveal in Finder", action: #selector(openCheckoutClicked(_:)), icon: makeSymbolIcon("folder"), object: session.checkoutPath, in: detail)
                        _ = actionItem("Copy Path", action: #selector(copyTextClicked(_:)), icon: makeSymbolIcon("doc.on.doc"), object: session.checkoutPath, in: detail)
                    }
                }
                if sessionItems.count > 8 {
                    infoRow("+\(sessionItems.count - 8) more (run kith status)")
                }
                addedTopSection = true
            }

            let queued = coordination["queued"] as? [[String: Any]] ?? []
            let using = coordination["using"] as? [[String: Any]] ?? []
            let hasSubmenus = !queued.isEmpty || !using.isEmpty || !worktrees.isEmpty || !linkedContracts.isEmpty || !contractWarnings.isEmpty

            if addedTopSection && hasSubmenus {
                menu.addItem(NSMenuItem.separator())
            }

            if !queued.isEmpty {
                let sub = submenuItem("Queued tasks (\(queued.count))", icon: makeSymbolIcon("checklist"))
                for row in queued.prefix(12) {
                    let scopes = (row["scopes"] as? [String] ?? []).joined(separator: ", ")
                    infoRow("\(row["title"] ?? "Task")\(scopes.isEmpty ? "" : " (\(scopes))")", in: sub)
                }
            }

            if !using.isEmpty {
                let sub = submenuItem("Shared resources (\(using.count))", icon: makeSymbolIcon("network"))
                for row in using.prefix(12) {
                    infoRow("\(row["agentId"] ?? "Agent"): \(row["resource"] ?? "resource") (\(row["detail"] ?? "Reserved"))", in: sub)
                }
            }

            if !worktrees.isEmpty {
                let sub = submenuItem("Checkouts (\(worktrees.count))", icon: makeSymbolIcon("arrow.triangle.branch"))
                for row in worktrees.prefix(25) {
                    checkoutRow(row, in: sub)
                }
            }

            if !linkedContracts.isEmpty || !contractWarnings.isEmpty {
                let sub = submenuItem("Linked contracts (\(linkedContracts.count))", icon: makeSymbolIcon("link"))
                for warning in contractWarnings.prefix(6) { infoRow(warning, in: sub) }
                for row in linkedContracts.prefix(8) {
                    let alias = row["alias"] as? String ?? "@contract"
                    let repo = row["sourceRepoName"] as? String ?? "repo"
                    let file = row["filePath"] as? String ?? "file"
                    infoRow("\(alias) -> \(repo)/\(file)", in: sub)
                }
            }
        }

        menu.addItem(NSMenuItem.separator())

        let wsMenu = submenuItem("Workspaces", icon: makeSymbolIcon("folder.badge.gearshape"))
        for ws in recentWorkspaces where FileManager.default.fileExists(atPath: ws) {
            let name = URL(fileURLWithPath: ws).lastPathComponent
            let item = actionItem(name, action: #selector(switchWorkspaceClicked(_:)), object: ws, in: wsMenu)
            item.toolTip = ws
            item.state = (ws == watchDir) ? .on : .off
        }
        wsMenu.addItem(NSMenuItem.separator())
        _ = actionItem("Choose Folder...", action: #selector(chooseWorkspaceClicked), icon: makeSymbolIcon("folder.badge.plus"), in: wsMenu)

        menu.addItem(NSMenuItem.separator())
        _ = actionItem("Open Status in Terminal", action: #selector(openStatusInTerminalClicked), icon: makeSymbolIcon("terminal"))
        _ = actionItem("Open in Cursor", action: #selector(openInCursorClicked(_:)), icon: makeSymbolIcon("macwindow"), object: watchDir)
        if available {
            _ = actionItem("Run Doctor", action: #selector(runDoctorInTerminalClicked), icon: makeSymbolIcon("stethoscope"))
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
        if isDaemonMode {
            return shellQuote(kithCliPath)
        }
        return "\(shellQuote(kithCliPath)) \(shellQuote(kithScriptPath))"
    }

    @objc func openStatusInTerminalClicked() {
        runInTerminal("cd \(shellQuote(watchDir)) && \(cliInvocationPrefix()) status --human")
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
