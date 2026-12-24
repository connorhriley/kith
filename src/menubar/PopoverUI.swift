import AppKit
import Foundation

struct KithPopoverSnapshot {
    let watchDir: String
    let hasPolled: Bool
    let available: Bool
    let lastError: String?
    let coordination: [String: Any]
    let worktrees: [[String: Any]]
    let collisions: [[String: Any]]
    let recentEdits: [[String: Any]]
    let repos: [String]
    let recentWorkspaces: [String]
    let isDaemonMode: Bool
}

protocol KithPopoverActions: AnyObject {
    func popoverSelectWorkspace(_ path: String)
    func popoverChooseWorkspace()
    func popoverRefresh()
    func popoverOpenLiveFleet()
    func popoverOpenStatus()
    func popoverRunDoctor()
    func popoverRunRepair()
    func popoverRunGC()
    func popoverQuit()
    func popoverOpenPath(_ path: String, inEditor editor: InstalledEditor?)
    func popoverOpenInTerminal(_ path: String)
    func popoverRevealInFinder(_ path: String)
    func popoverCopyText(_ text: String)
    func popoverReleaseSession(repoPath: String, sessionId: String)
}

private enum PopoverTab: Int {
    case activity = 0
    case handoffs = 1
}

private final class FlippedView: NSView {
    override var isFlipped: Bool { true }
}

private final class HairlineView: NSView {
    var opacity: CGFloat = 0.09
    var heightPt: CGFloat = 0.5
    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
    }
    required init?(coder: NSCoder) { fatalError() }
    override func updateLayer() {
        let isDark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        let base = isDark ? NSColor.white : NSColor.black
        layer?.backgroundColor = base.withAlphaComponent(opacity).cgColor
    }
    override var intrinsicContentSize: NSSize {
        NSSize(width: NSView.noIntrinsicMetric, height: heightPt)
    }
}

/// Custom macOS pill-track segmented control matching native Control Center / Tahoe geometry.
private final class SegmentedPillBar: NSView {
    var onSelect: ((Int) -> Void)?
    private(set) var selectedIndex: Int = 0
    private var buttons: [ActionButton] = []
    private let stack = NSStackView()

    init(titles: [String]) {
        super.init(frame: .zero)
        wantsLayer = true
        translatesAutoresizingMaskIntoConstraints = false

        stack.translatesAutoresizingMaskIntoConstraints = false
        stack.orientation = .horizontal
        stack.alignment = .centerY
        stack.distribution = .fillEqually
        stack.spacing = 2
        addSubview(stack)
        NSLayoutConstraint.activate([
            stack.topAnchor.constraint(equalTo: topAnchor, constant: 2.5),
            stack.bottomAnchor.constraint(equalTo: bottomAnchor, constant: -2.5),
            stack.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 2.5),
            stack.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -2.5)
        ])

        for (i, t) in titles.enumerated() {
            let btn = ActionButton()
            btn.translatesAutoresizingMaskIntoConstraints = false
            btn.font = NSFont.systemFont(ofSize: 11.5, weight: .medium)
            btn.cornerRadius = 6
            btn.onPress = { [weak self] in
                guard let self = self, self.selectedIndex != i else { return }
                self.selectedIndex = i
                self.updateVisuals()
                self.onSelect?(i)
            }
            btn.setStyledTitle(t, normalColor: .secondaryLabelColor, hoverColor: .labelColor)
            buttons.append(btn)
            stack.addArrangedSubview(btn)
            btn.heightAnchor.constraint(equalTo: stack.heightAnchor).isActive = true
        }
        updateVisuals()
    }
    required init?(coder: NSCoder) { fatalError() }

    func setTitle(_ title: String, at index: Int) {
        guard index >= 0 && index < buttons.count else { return }
        let selected = (index == selectedIndex)
        buttons[index].setStyledTitle(
            title,
            normalColor: selected ? .labelColor : .secondaryLabelColor,
            hoverColor: .labelColor,
            weight: selected ? .semibold : .medium
        )
    }

    func select(_ index: Int) {
        selectedIndex = index
        updateVisuals()
    }

    override func updateLayer() {
        let isDark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        layer?.cornerRadius = 8
        layer?.backgroundColor = (isDark ? NSColor.white.withAlphaComponent(0.055) : NSColor.black.withAlphaComponent(0.055)).cgColor
        updateVisuals()
    }

    private func updateVisuals() {
        let isDark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        let activeFill = isDark ? NSColor.white.withAlphaComponent(0.13) : NSColor.white.withAlphaComponent(0.92)
        let activeBorder = isDark ? NSColor.white.withAlphaComponent(0.10) : NSColor.black.withAlphaComponent(0.08)
        for (i, btn) in buttons.enumerated() {
            let selected = (i == selectedIndex)
            let currentTitle = btn.plainTitleText
            btn.normalFill = selected ? activeFill : .clear
            btn.hoverFill = selected ? activeFill : NSColor.labelColor.withAlphaComponent(0.05)
            btn.borderTint = selected ? activeBorder : nil
            btn.setStyledTitle(
                currentTitle,
                normalColor: selected ? .labelColor : .secondaryLabelColor,
                hoverColor: .labelColor,
                weight: selected ? .semibold : .medium
            )
            btn.needsDisplay = true
        }
    }
}

/// Native macOS grouped surface container (Settings / Control Center / OrbStack style).
private final class SurfaceCardView: NSView {
    let stack = NSStackView()
    var fillTint: NSColor? = nil
    var borderTint: NSColor? = nil
    var radius: CGFloat = 10

    init(fill: NSColor? = nil, border: NSColor? = nil, radius: CGFloat = 10) {
        self.fillTint = fill
        self.borderTint = border
        self.radius = radius
        super.init(frame: .zero)
        wantsLayer = true
        translatesAutoresizingMaskIntoConstraints = false

        stack.translatesAutoresizingMaskIntoConstraints = false
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 0
        addSubview(stack)
        NSLayoutConstraint.activate([
            stack.topAnchor.constraint(equalTo: topAnchor),
            stack.leadingAnchor.constraint(equalTo: leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: trailingAnchor),
            stack.bottomAnchor.constraint(equalTo: bottomAnchor)
        ])
    }
    required init?(coder: NSCoder) { fatalError() }

    override func updateLayer() {
        layer?.cornerRadius = radius
        layer?.masksToBounds = true
        let isDark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        let defaultFill = isDark
            ? NSColor.white.withAlphaComponent(0.045)
            : NSColor.black.withAlphaComponent(0.032)
        let defaultBorder = isDark
            ? NSColor.white.withAlphaComponent(0.085)
            : NSColor.black.withAlphaComponent(0.075)
        layer?.backgroundColor = (fillTint ?? defaultFill).cgColor
        layer?.borderWidth = 0.5
        layer?.borderColor = (borderTint ?? defaultBorder).cgColor
    }

    func addRow(_ view: NSView, divider: Bool = false, dividerInset: CGFloat = 12) {
        if divider && !stack.arrangedSubviews.isEmpty {
            let wrap = NSView()
            wrap.translatesAutoresizingMaskIntoConstraints = false
            let line = HairlineView()
            line.opacity = 0.085
            line.heightPt = 0.5
            line.translatesAutoresizingMaskIntoConstraints = false
            wrap.addSubview(line)
            NSLayoutConstraint.activate([
                line.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: dividerInset),
                line.trailingAnchor.constraint(equalTo: wrap.trailingAnchor),
                line.topAnchor.constraint(equalTo: wrap.topAnchor),
                line.bottomAnchor.constraint(equalTo: wrap.bottomAnchor),
                wrap.heightAnchor.constraint(equalToConstant: 0.5)
            ])
            stack.addArrangedSubview(wrap)
            wrap.widthAnchor.constraint(equalTo: stack.widthAnchor).isActive = true
        }
        view.translatesAutoresizingMaskIntoConstraints = false
        stack.addArrangedSubview(view)
        view.widthAnchor.constraint(equalTo: stack.widthAnchor).isActive = true
    }
}

/// Guarantees at most one row is ever visually hovered (prevents stuck highlights on fast mouse movement or scroll).
private final class HoverCoordinator {
    static let shared = HoverCoordinator()
    private weak var current: HoverRowView?

    func enter(_ row: HoverRowView) {
        if current !== row {
            current?.clearHover()
            current = row
        }
    }

    func exit(_ row: HoverRowView) {
        if current === row {
            current = nil
        }
    }

    func reset() {
        current?.clearHover()
        current = nil
    }
}

/// Interactive row with smooth native hover fill and optional hover-revealed controls.
private final class HoverRowView: NSView {
    var onClick: (() -> Void)?
    var onHoverChange: ((Bool) -> Void)?
    var cornerRadius: CGFloat = 0
    var baseFill: NSColor? = nil
    var hoverAlpha: CGFloat = 0.06
    private var hovered = false
    private var tracking: NSTrackingArea?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
    }
    required init?(coder: NSCoder) { fatalError() }

    func clearHover() {
        guard hovered else { return }
        hovered = false
        needsDisplay = true
        onHoverChange?(false)
    }

    override func viewWillMove(toWindow newWindow: NSWindow?) {
        if newWindow == nil {
            HoverCoordinator.shared.exit(self)
            hovered = false
        }
        super.viewWillMove(toWindow: newWindow)
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = tracking { removeTrackingArea(existing) }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        tracking = area
    }

    override func updateLayer() {
        layer?.cornerRadius = cornerRadius
        if hovered && onClick != nil {
            layer?.backgroundColor = NSColor.labelColor.withAlphaComponent(hoverAlpha).cgColor
        } else if let fill = baseFill {
            layer?.backgroundColor = fill.cgColor
        } else {
            layer?.backgroundColor = NSColor.clear.cgColor
        }
    }

    override func mouseEntered(with event: NSEvent) {
        HoverCoordinator.shared.enter(self)
        hovered = true
        needsDisplay = true
        onHoverChange?(true)
    }

    override func mouseExited(with event: NSEvent) {
        HoverCoordinator.shared.exit(self)
        hovered = false
        needsDisplay = true
        onHoverChange?(false)
    }

    override func mouseUp(with event: NSEvent) {
        let pt = convert(event.locationInWindow, from: nil)
        if bounds.contains(pt), let onClick = onClick {
            HoverCoordinator.shared.reset()
            onClick()
        }
    }
}

/// Crisp borderless button with smooth native hover surface, attributed text tint, and clean optical padding.
private final class ActionButton: NSButton {
    var onPress: (() -> Void)?
    var normalFill: NSColor = .clear
    var hoverFill: NSColor = NSColor.labelColor.withAlphaComponent(0.085)
    var borderTint: NSColor? = nil
    var normalTextColor: NSColor? = nil
    var hoverTextColor: NSColor? = nil
    var cornerRadius: CGFloat = 6
    var horizontalPad: CGFloat = 0
    private(set) var plainTitleText: String = ""
    private var styledWeight: NSFont.Weight = .medium
    private var styledSize: CGFloat = 11.5
    private var hovered = false
    private var tracking: NSTrackingArea?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        isBordered = false
        wantsLayer = true
        target = self
        action = #selector(handlePress)
    }
    required init?(coder: NSCoder) { fatalError() }

    func setStyledTitle(_ text: String, normalColor: NSColor, hoverColor: NSColor, size: CGFloat = 11.5, weight: NSFont.Weight = .medium) {
        plainTitleText = text
        normalTextColor = normalColor
        hoverTextColor = hoverColor
        styledSize = size
        styledWeight = weight
        applyTitleStyle()
    }

    private func applyTitleStyle() {
        guard !plainTitleText.isEmpty, let normal = normalTextColor else { return }
        let color = hovered ? (hoverTextColor ?? normal) : normal
        let para = NSMutableParagraphStyle()
        para.alignment = alignment
        attributedTitle = NSAttributedString(
            string: plainTitleText,
            attributes: [
                .font: NSFont.systemFont(ofSize: styledSize, weight: styledWeight),
                .foregroundColor: color,
                .paragraphStyle: para
            ]
        )
    }

    override func viewWillMove(toWindow newWindow: NSWindow?) {
        if newWindow == nil { hovered = false }
        super.viewWillMove(toWindow: newWindow)
    }

    override var intrinsicContentSize: NSSize {
        let base = super.intrinsicContentSize
        guard horizontalPad > 0 else { return base }
        return NSSize(width: base.width + horizontalPad * 2, height: base.height)
    }

    @objc private func handlePress() {
        hovered = false
        applyTitleStyle()
        needsDisplay = true
        onPress?()
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = tracking { removeTrackingArea(existing) }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        tracking = area
    }

    override func updateLayer() {
        layer?.cornerRadius = cornerRadius
        layer?.backgroundColor = (hovered ? hoverFill : normalFill).cgColor
        if let bt = borderTint {
            layer?.borderWidth = 0.5
            layer?.borderColor = bt.cgColor
        } else {
            layer?.borderWidth = 0
        }
        applyTitleStyle()
    }

    override func mouseEntered(with event: NSEvent) {
        hovered = true
        applyTitleStyle()
        needsDisplay = true
    }

    override func mouseExited(with event: NSEvent) {
        hovered = false
        applyTitleStyle()
        needsDisplay = true
    }
}

/// Clean macOS recessed container for expanded inline drawers inside a card.
private final class DrawerWellView: NSView {
    let stack = NSStackView()
    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        translatesAutoresizingMaskIntoConstraints = false

        let topLine = HairlineView()
        topLine.opacity = 0.08
        topLine.heightPt = 0.5
        topLine.translatesAutoresizingMaskIntoConstraints = false
        addSubview(topLine)

        stack.translatesAutoresizingMaskIntoConstraints = false
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 2
        stack.edgeInsets = NSEdgeInsets(top: 7, left: 10, bottom: 8, right: 10)
        addSubview(stack)

        NSLayoutConstraint.activate([
            topLine.topAnchor.constraint(equalTo: topAnchor),
            topLine.leadingAnchor.constraint(equalTo: leadingAnchor),
            topLine.trailingAnchor.constraint(equalTo: trailingAnchor),
            stack.topAnchor.constraint(equalTo: topLine.bottomAnchor),
            stack.leadingAnchor.constraint(equalTo: leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: trailingAnchor),
            stack.bottomAnchor.constraint(equalTo: bottomAnchor)
        ])
    }
    required init?(coder: NSCoder) { fatalError() }

    override func updateLayer() {
        let isDark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        layer?.backgroundColor = (isDark
            ? NSColor.black.withAlphaComponent(0.18)
            : NSColor.black.withAlphaComponent(0.025)).cgColor
    }

    func addItem(_ view: NSView) {
        view.translatesAutoresizingMaskIntoConstraints = false
        stack.addArrangedSubview(view)
        view.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
    }
}

final class KithPopoverViewController: NSViewController {
    weak var actions: KithPopoverActions?
    var onPreferredSizeChange: ((NSSize) -> Void)?

    private let popoverWidth: CGFloat = 364
    private let maxPopoverHeight: CGFloat = 556
    private let minPopoverHeight: CGFloat = 216

    private var snapshot: KithPopoverSnapshot?
    private var selectedTab: PopoverTab = .activity
    private var expandedRepos = Set<String>()
    private var expandedSessions = Set<String>()
    private var autoExpandedOnce = false
    private var showCleanRepos = false
    private var copiedHandoffId: String?

    private var rootEffectView: NSVisualEffectView!
    private var headerContainer: NSView!
    private var workspaceTitleLabel: NSTextField!
    private var workspaceRow: HoverRowView!
    private var metaLabel: NSTextField!
    private var tabControl: SegmentedPillBar!
    private var tabContainer: NSView!
    private var tabContainerHeight: NSLayoutConstraint!
    private var scrollView: NSScrollView!
    private var docView: FlippedView!
    private var contentStack: NSStackView!
    private var footerContainer: NSView!

    override func loadView() {
        let effect = NSVisualEffectView(frame: NSRect(x: 0, y: 0, width: popoverWidth, height: 360))
        effect.material = .popover
        effect.blendingMode = .behindWindow
        effect.state = .followsWindowActiveState
        self.rootEffectView = effect
        self.view = effect

        setupHeader()
        setupTabs()
        setupScrollBody()
        setupFooter()

        let topSep = HairlineView()
        topSep.opacity = 0.09
        topSep.heightPt = 0.5
        topSep.translatesAutoresizingMaskIntoConstraints = false
        let botSep = HairlineView()
        botSep.opacity = 0.09
        botSep.heightPt = 0.5
        botSep.translatesAutoresizingMaskIntoConstraints = false

        effect.addSubview(headerContainer)
        effect.addSubview(tabContainer)
        effect.addSubview(topSep)
        effect.addSubview(scrollView)
        effect.addSubview(botSep)
        effect.addSubview(footerContainer)

        tabContainerHeight = tabContainer.heightAnchor.constraint(equalToConstant: 32)

        NSLayoutConstraint.activate([
            headerContainer.topAnchor.constraint(equalTo: effect.topAnchor),
            headerContainer.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            headerContainer.trailingAnchor.constraint(equalTo: effect.trailingAnchor),

            tabContainer.topAnchor.constraint(equalTo: headerContainer.bottomAnchor),
            tabContainer.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            tabContainer.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
            tabContainerHeight,

            topSep.topAnchor.constraint(equalTo: tabContainer.bottomAnchor),
            topSep.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            topSep.trailingAnchor.constraint(equalTo: effect.trailingAnchor),

            scrollView.topAnchor.constraint(equalTo: topSep.bottomAnchor),
            scrollView.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            scrollView.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
            scrollView.bottomAnchor.constraint(equalTo: botSep.topAnchor),

            botSep.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            botSep.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
            botSep.bottomAnchor.constraint(equalTo: footerContainer.topAnchor),

            footerContainer.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
            footerContainer.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
            footerContainer.bottomAnchor.constraint(equalTo: effect.bottomAnchor),
            footerContainer.heightAnchor.constraint(equalToConstant: 36)
        ])
    }

    private func setupHeader() {
        headerContainer = NSView()
        headerContainer.translatesAutoresizingMaskIntoConstraints = false

        let brandMark = NSImageView(image: makeKithMarkImage(size: 20, template: false))
        brandMark.translatesAutoresizingMaskIntoConstraints = false
        brandMark.imageScaling = .scaleProportionallyUpOrDown

        // Custom aligned workspace switcher (exact baseline alignment with disclosure chevron).
        workspaceRow = HoverRowView()
        workspaceRow.translatesAutoresizingMaskIntoConstraints = false
        workspaceRow.cornerRadius = 6
        workspaceRow.hoverAlpha = 0.075
        workspaceRow.onClick = { [weak self] in self?.showWorkspacePicker() }

        workspaceTitleLabel = NSTextField(labelWithString: "Kith")
        workspaceTitleLabel.translatesAutoresizingMaskIntoConstraints = false
        workspaceTitleLabel.font = NSFont.systemFont(ofSize: 13.5, weight: .semibold)
        workspaceTitleLabel.textColor = .labelColor
        workspaceTitleLabel.lineBreakMode = .byTruncatingTail

        let chevron = NSImageView(image: makeSymbolIcon("chevron.up.chevron.down", color: .tertiaryLabelColor, size: 9, weight: .semibold) ?? NSImage())
        chevron.translatesAutoresizingMaskIntoConstraints = false

        workspaceRow.addSubview(workspaceTitleLabel)
        workspaceRow.addSubview(chevron)
        NSLayoutConstraint.activate([
            workspaceTitleLabel.leadingAnchor.constraint(equalTo: workspaceRow.leadingAnchor, constant: 4),
            workspaceTitleLabel.topAnchor.constraint(equalTo: workspaceRow.topAnchor, constant: 1.5),
            workspaceTitleLabel.bottomAnchor.constraint(equalTo: workspaceRow.bottomAnchor, constant: -1.5),
            chevron.leadingAnchor.constraint(equalTo: workspaceTitleLabel.trailingAnchor, constant: 5),
            chevron.trailingAnchor.constraint(equalTo: workspaceRow.trailingAnchor, constant: -5),
            chevron.centerYAnchor.constraint(equalTo: workspaceTitleLabel.centerYAnchor, constant: 0.5),
            chevron.widthAnchor.constraint(equalToConstant: 10),
            chevron.heightAnchor.constraint(equalToConstant: 12)
        ])

        metaLabel = NSTextField(labelWithString: "Connecting...")
        metaLabel.translatesAutoresizingMaskIntoConstraints = false
        metaLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .regular)
        metaLabel.textColor = .secondaryLabelColor
        metaLabel.lineBreakMode = .byTruncatingTail

        let fleetBtn = makeHeaderIconButton(symbol: "waveform.path.ecg", tooltip: "Open Live Fleet (kith top)") { [weak self] in
            self?.actions?.popoverOpenLiveFleet()
        }
        let refreshBtn = makeHeaderIconButton(symbol: "arrow.clockwise", tooltip: "Refresh (⌘R)") { [weak self] in
            self?.actions?.popoverRefresh()
        }

        headerContainer.addSubview(brandMark)
        headerContainer.addSubview(workspaceRow)
        headerContainer.addSubview(metaLabel)
        headerContainer.addSubview(fleetBtn)
        headerContainer.addSubview(refreshBtn)

        NSLayoutConstraint.activate([
            brandMark.leadingAnchor.constraint(equalTo: headerContainer.leadingAnchor, constant: 14),
            brandMark.centerYAnchor.constraint(equalTo: headerContainer.centerYAnchor, constant: 1),
            brandMark.widthAnchor.constraint(equalToConstant: 20),
            brandMark.heightAnchor.constraint(equalToConstant: 20),

            workspaceRow.leadingAnchor.constraint(equalTo: brandMark.trailingAnchor, constant: 7),
            workspaceRow.topAnchor.constraint(equalTo: headerContainer.topAnchor, constant: 10),
            workspaceRow.trailingAnchor.constraint(lessThanOrEqualTo: fleetBtn.leadingAnchor, constant: -8),

            metaLabel.leadingAnchor.constraint(equalTo: brandMark.trailingAnchor, constant: 11),
            metaLabel.topAnchor.constraint(equalTo: workspaceRow.bottomAnchor, constant: 1),
            metaLabel.bottomAnchor.constraint(equalTo: headerContainer.bottomAnchor, constant: -9),
            metaLabel.trailingAnchor.constraint(lessThanOrEqualTo: fleetBtn.leadingAnchor, constant: -8),

            refreshBtn.trailingAnchor.constraint(equalTo: headerContainer.trailingAnchor, constant: -12),
            refreshBtn.centerYAnchor.constraint(equalTo: headerContainer.centerYAnchor, constant: 1),
            refreshBtn.widthAnchor.constraint(equalToConstant: 26),
            refreshBtn.heightAnchor.constraint(equalToConstant: 26),

            fleetBtn.trailingAnchor.constraint(equalTo: refreshBtn.leadingAnchor, constant: -2),
            fleetBtn.centerYAnchor.constraint(equalTo: headerContainer.centerYAnchor, constant: 1),
            fleetBtn.widthAnchor.constraint(equalToConstant: 26),
            fleetBtn.heightAnchor.constraint(equalToConstant: 26)
        ])
    }

    private func setupTabs() {
        tabContainer = NSView()
        tabContainer.translatesAutoresizingMaskIntoConstraints = false

        tabControl = SegmentedPillBar(titles: ["Activity", "Handoffs"])
        tabControl.onSelect = { [weak self] idx in
            self?.selectedTab = PopoverTab(rawValue: idx) ?? .activity
            self?.render()
        }

        tabContainer.addSubview(tabControl)
        NSLayoutConstraint.activate([
            tabControl.leadingAnchor.constraint(equalTo: tabContainer.leadingAnchor, constant: 12),
            tabControl.trailingAnchor.constraint(equalTo: tabContainer.trailingAnchor, constant: -12),
            tabControl.topAnchor.constraint(equalTo: tabContainer.topAnchor, constant: 1),
            tabControl.bottomAnchor.constraint(equalTo: tabContainer.bottomAnchor, constant: -9)
        ])
    }

    private func setupScrollBody() {
        scrollView = NSScrollView()
        scrollView.translatesAutoresizingMaskIntoConstraints = false
        scrollView.drawsBackground = false
        scrollView.borderType = .noBorder
        scrollView.hasVerticalScroller = true
        scrollView.hasHorizontalScroller = false
        scrollView.autohidesScrollers = true
        scrollView.scrollerStyle = .overlay

        docView = FlippedView()
        docView.translatesAutoresizingMaskIntoConstraints = false

        contentStack = NSStackView()
        contentStack.translatesAutoresizingMaskIntoConstraints = false
        contentStack.orientation = .vertical
        contentStack.alignment = .leading
        contentStack.spacing = 6
        contentStack.edgeInsets = NSEdgeInsets(top: 10, left: 12, bottom: 12, right: 12)

        docView.addSubview(contentStack)
        scrollView.documentView = docView

        NSLayoutConstraint.activate([
            docView.widthAnchor.constraint(equalTo: scrollView.contentView.widthAnchor),
            contentStack.topAnchor.constraint(equalTo: docView.topAnchor),
            contentStack.leadingAnchor.constraint(equalTo: docView.leadingAnchor),
            contentStack.trailingAnchor.constraint(equalTo: docView.trailingAnchor),
            contentStack.bottomAnchor.constraint(equalTo: docView.bottomAnchor)
        ])
    }

    private func setupFooter() {
        footerContainer = NSView()
        footerContainer.translatesAutoresizingMaskIntoConstraints = false

        let statusBtn = makeFooterButton("Status") { [weak self] in self?.actions?.popoverOpenStatus() }
        let doctorBtn = makeFooterButton("Doctor") { [weak self] in self?.actions?.popoverRunDoctor() }
        let gcBtn = makeFooterButton("Compact") { [weak self] in self?.actions?.popoverRunGC() }
        let quitBtn = makeFooterButton("Quit") { [weak self] in self?.actions?.popoverQuit() }

        for b in [statusBtn, doctorBtn, gcBtn, quitBtn] {
            footerContainer.addSubview(b)
        }

        NSLayoutConstraint.activate([
            statusBtn.leadingAnchor.constraint(equalTo: footerContainer.leadingAnchor, constant: 10),
            statusBtn.centerYAnchor.constraint(equalTo: footerContainer.centerYAnchor),

            doctorBtn.leadingAnchor.constraint(equalTo: statusBtn.trailingAnchor, constant: 2),
            doctorBtn.centerYAnchor.constraint(equalTo: footerContainer.centerYAnchor),

            gcBtn.leadingAnchor.constraint(equalTo: doctorBtn.trailingAnchor, constant: 2),
            gcBtn.centerYAnchor.constraint(equalTo: footerContainer.centerYAnchor),

            quitBtn.trailingAnchor.constraint(equalTo: footerContainer.trailingAnchor, constant: -10),
            quitBtn.centerYAnchor.constraint(equalTo: footerContainer.centerYAnchor)
        ])
    }

    private func makeHeaderIconButton(symbol: String, tooltip: String, onPress: @escaping () -> Void) -> ActionButton {
        let btn = ActionButton()
        btn.translatesAutoresizingMaskIntoConstraints = false
        btn.image = makeSymbolIcon(symbol, color: .secondaryLabelColor, size: 13, weight: .medium)
        btn.toolTip = tooltip
        btn.cornerRadius = 6
        btn.onPress = onPress
        return btn
    }

    private func makeFooterButton(_ title: String, onPress: @escaping () -> Void) -> ActionButton {
        let btn = ActionButton()
        btn.translatesAutoresizingMaskIntoConstraints = false
        btn.setStyledTitle(title, normalColor: .secondaryLabelColor, hoverColor: .labelColor, size: 11.5, weight: .medium)
        btn.cornerRadius = 5
        btn.horizontalPad = 8
        btn.onPress = onPress
        NSLayoutConstraint.activate([btn.heightAnchor.constraint(equalToConstant: 24)])
        return btn
    }

    private func showWorkspacePicker() {
        guard let snap = snapshot else { return }
        let menu = NSMenu()
        menu.autoenablesItems = false
        var seen = Set<String>()
        let candidates = snap.recentWorkspaces + snap.repos
        for raw in candidates where FileManager.default.fileExists(atPath: raw) {
            let std = radarCanonicalPath(raw)
            if seen.contains(std) { continue }
            seen.insert(std)
            let name = URL(fileURLWithPath: std).lastPathComponent
            let item = NSMenuItem(title: name, action: #selector(workspaceMenuItemClicked(_:)), keyEquivalent: "")
            item.target = self
            item.representedObject = std
            item.toolTip = std
            item.state = (std == radarCanonicalPath(snap.watchDir)) ? .on : .off
            menu.addItem(item)
        }
        menu.addItem(NSMenuItem.separator())
        let choose = NSMenuItem(title: "Choose Folder...", action: #selector(chooseFolderMenuItemClicked), keyEquivalent: "")
        choose.target = self
        choose.image = makeSymbolIcon("folder.badge.plus", size: 12.5)
        menu.addItem(choose)

        let pt = NSPoint(x: 0, y: workspaceRow.bounds.height + 4)
        menu.popUp(positioning: nil, at: pt, in: workspaceRow)
    }

    @objc private func workspaceMenuItemClicked(_ sender: NSMenuItem) {
        if let path = sender.representedObject as? String {
            expandedRepos.removeAll()
            expandedSessions.removeAll()
            autoExpandedOnce = false
            actions?.popoverSelectWorkspace(path)
        }
    }

    @objc private func chooseFolderMenuItemClicked() {
        actions?.popoverChooseWorkspace()
    }

    // Exposed for deterministic headless preview rendering.
    func setPreviewState(tab: Int = 0, expandRepoName: String? = nil, expandFirstSession: Bool = false) {
        selectedTab = PopoverTab(rawValue: tab) ?? .activity
        if isViewLoaded { tabControl.select(selectedTab.rawValue) }
        expandedRepos.removeAll()
        expandedSessions.removeAll()
        autoExpandedOnce = true
        if let snap = snapshot {
            if let rn = expandRepoName {
                let repos = snap.coordination["repoSummaries"] as? [[String: Any]] ?? []
                if let match = repos.first(where: { ($0["name"] as? String) == rn }),
                   let p = match["path"] as? String {
                    expandedRepos.insert(p)
                }
            }
            if expandFirstSession {
                let working = snap.coordination["working"] as? [[String: Any]] ?? []
                if let sid = working.first?["agentId"] as? String {
                    expandedSessions.insert(sid)
                }
            }
        }
        if isViewLoaded { render() }
    }

    func update(snapshot: KithPopoverSnapshot) {
        self.snapshot = snapshot
        if !isViewLoaded { return }
        render()
    }

    func preferredSizeForCurrentContent() -> NSSize {
        view.layoutSubtreeIfNeeded()
        docView.layoutSubtreeIfNeeded()
        let contentHeight = contentStack.fittingSize.height
        let headerHeight = max(headerContainer.fittingSize.height, 52)
        let tabHeight = tabContainerHeight.constant
        let footerHeight: CGFloat = 36
        let desiredHeight = min(maxPopoverHeight, max(minPopoverHeight, headerHeight + tabHeight + contentHeight + footerHeight + 2))
        return NSSize(width: popoverWidth, height: ceil(desiredHeight))
    }

    private func render() {
        HoverCoordinator.shared.reset()
        guard let snap = snapshot else { return }
        let savedScrollY = scrollView.contentView.bounds.origin.y

        let wsName = URL(fileURLWithPath: snap.watchDir).lastPathComponent
        workspaceTitleLabel.stringValue = radarLabel(wsName)
        workspaceRow.toolTip = snap.watchDir

        let coord = snap.coordination
        let sessionsCount = coord["sessions"] as? Int ?? 0
        let locksCount = coord["locksCount"] as? Int ?? 0
        let dirtyTotal = coord["dirtyCount"] as? Int ?? 0
        let reposCount = max(coord["reposCount"] as? Int ?? 0, snap.repos.count)
        let branchName = coord["branch"] as? String ?? ""
        let handoffs = coord["handoffs"] as? [[String: Any]] ?? []

        // Only show segmented tabs when handoffs exist and daemon is reachable.
        let showTabs = snap.available && !handoffs.isEmpty
        tabContainer.isHidden = !showTabs
        tabContainerHeight.constant = showTabs ? 34 : 0
        if showTabs {
            tabControl.setTitle("Activity", at: 0)
            tabControl.setTitle("Handoffs (\(handoffs.count))", at: 1)
            tabControl.select(selectedTab.rawValue)
        } else {
            selectedTab = .activity
        }

        if !snap.hasPolled {
            metaLabel.stringValue = "Connecting..."
        } else if !snap.available {
            metaLabel.stringValue = "Daemon unreachable"
        } else {
            var parts: [String] = []
            if reposCount > 1 {
                parts.append("\(reposCount) repos")
            } else if !branchName.isEmpty {
                parts.append(branchName)
            }
            if sessionsCount > 0 {
                parts.append("\(sessionsCount) active")
            }
            if locksCount > 0 {
                parts.append("\(locksCount) lock\(locksCount == 1 ? "" : "s")")
            }
            if dirtyTotal > 0 {
                parts.append("\(dirtyTotal) changed")
            }
            if parts.isEmpty { parts.append("Clean") }
            metaLabel.stringValue = parts.joined(separator: " · ")
        }

        for sub in contentStack.arrangedSubviews {
            contentStack.removeArrangedSubview(sub)
            sub.removeFromSuperview()
        }

        if !snap.hasPolled {
            addFullWidth(makeEmptyMessage("Scanning workspace..."))
        } else if !snap.available {
            let errText = snap.lastError ?? "Status unavailable for this workspace."
            addFullWidth(makeAlertCard(
                title: "Daemon offline",
                subtitle: errText,
                isError: true,
                targetPath: snap.watchDir,
                extraButtonTitle: "Run Doctor",
                extraAction: { [weak self] in self?.actions?.popoverRunDoctor() }
            ))
        } else if selectedTab == .handoffs {
            renderHandoffsTab(handoffs)
        } else {
            renderActivityTab(snap, coord: coord)
        }

        let targetSize = preferredSizeForCurrentContent()
        onPreferredSizeChange?(targetSize)

        if savedScrollY > 0 {
            let maxY = max(0, contentStack.fittingSize.height - scrollView.contentView.bounds.height)
            scrollView.contentView.scroll(to: NSPoint(x: 0, y: min(savedScrollY, maxY)))
            scrollView.reflectScrolledClipView(scrollView.contentView)
        }
    }

    private func renderActivityTab(_ snap: KithPopoverSnapshot, coord: [String: Any]) {
        let attention = coord["attention"] as? [[String: Any]] ?? []
        let working = coord["working"] as? [[String: Any]] ?? []
        let repoSummaries = coord["repoSummaries"] as? [[String: Any]] ?? []
        let queued = coord["queued"] as? [[String: Any]] ?? []
        let using = coord["using"] as? [[String: Any]] ?? []

        // Keep sessions compact by default so Active Agents and all Repositories fit cleanly at a glance.
        autoExpandedOnce = true

        // 1. Overlaps & Attention (only rendered when something actually needs attention).
        if !snap.collisions.isEmpty || !attention.isEmpty {
            addSectionHeader("Needs Attention", trailing: "\(snap.collisions.count + attention.count)")
            for row in snap.collisions.prefix(4) {
                let fp = row["filePath"] as? String ?? "Overlapping file"
                let peers = row["repos"] as? [String] ?? []
                addFullWidth(makeAlertCard(
                    title: fp,
                    subtitle: "Divergent uncommitted copies across \(max(peers.count, 2)) worktrees.",
                    isError: true,
                    targetPath: peers.first ?? snap.watchDir
                ))
            }
            for row in attention.prefix(3) {
                let msg = row["message"] as? String ?? "Inspect saved work"
                let next = row["nextStep"] as? String ?? "Run kith doctor"
                addFullWidth(makeAlertCard(
                    title: msg,
                    subtitle: next,
                    isError: false,
                    targetPath: row["checkout"] as? String ?? snap.watchDir
                ))
            }
            addSpacer(4)
        }

        // 2. Active Agents inside one crisp grouped surface card.
        if !working.isEmpty {
            addSectionHeader("Active Agents", trailing: "\(working.count)")
            let card = SurfaceCardView()
            for (idx, row) in working.prefix(8).enumerated() {
                let itemView = makeSessionRowAndDrawer(row)
                card.addRow(itemView, divider: idx > 0, dividerInset: 12)
            }
            addFullWidth(card)
            if working.count > 8 {
                addFullWidth(makeMutedCaption("+\(working.count - 8) more active (open kith top)"))
            }
            addSpacer(4)
        }

        // 3. Repositories inside one crisp grouped surface card.
        if !repoSummaries.isEmpty {
            let activeOrDirty = repoSummaries.filter {
                ($0["sessionsCount"] as? Int ?? 0) > 0 ||
                ($0["locksCount"] as? Int ?? 0) > 0 ||
                ($0["dirtyCount"] as? Int ?? 0) > 0 ||
                ($0["overlapCount"] as? Int ?? 0) > 0
            }
            let cleanRepos = repoSummaries.filter {
                ($0["sessionsCount"] as? Int ?? 0) == 0 &&
                ($0["locksCount"] as? Int ?? 0) == 0 &&
                ($0["dirtyCount"] as? Int ?? 0) == 0 &&
                ($0["overlapCount"] as? Int ?? 0) == 0
            }

            let shownRepos = activeOrDirty.isEmpty ? Array(repoSummaries.prefix(6)) : Array(activeOrDirty.prefix(10))
            let trailing = activeOrDirty.isEmpty ? "\(repoSummaries.count) clean" : "\(activeOrDirty.count) with changes"
            addSectionHeader("Repositories", trailing: trailing)

            let repoCard = SurfaceCardView()
            for (idx, r) in shownRepos.enumerated() {
                repoCard.addRow(makeRepoRowAndDrawer(r), divider: idx > 0, dividerInset: 12)
            }
            if !activeOrDirty.isEmpty && !cleanRepos.isEmpty {
                repoCard.addRow(makeCleanReposToggle(cleanRepos), divider: true, dividerInset: 12)
            }
            addFullWidth(repoCard)
        } else if working.isEmpty {
            let wsName = URL(fileURLWithPath: snap.watchDir).lastPathComponent
            addFullWidth(makeEmptyMessage("No Git repositories found in \(wsName)."))
        }

        // 4. Optional Shared Resources & Queued Tasks when non-empty.
        if !using.isEmpty {
            addSpacer(4)
            addSectionHeader("Shared Resources", trailing: "\(using.count)")
            let card = SurfaceCardView()
            for (idx, u) in using.prefix(5).enumerated() {
                let agent = radarAgentDisplayName(u["agentId"] as? String ?? "Agent")
                let res = u["resource"] as? String ?? "resource"
                let det = u["detail"] as? String ?? ""
                card.addRow(makeCompactInfoRow(icon: "lock.shield", left: res, right: "\(agent)\(det.isEmpty ? "" : " · \(det)")"), divider: idx > 0, dividerInset: 12)
            }
            addFullWidth(card)
        }
        if !queued.isEmpty {
            addSpacer(4)
            addSectionHeader("Queued Tasks", trailing: "\(queued.count)")
            let card = SurfaceCardView()
            for (idx, q) in queued.prefix(4).enumerated() {
                card.addRow(makeCompactInfoRow(icon: "checklist", left: q["title"] as? String ?? "Task", right: "Queued"), divider: idx > 0, dividerInset: 12)
            }
            addFullWidth(card)
        }
    }

    private func renderHandoffsTab(_ handoffs: [[String: Any]]) {
        if handoffs.isEmpty {
            addFullWidth(makeEmptyMessage("No recent handoffs recorded."))
            return
        }
        addSectionHeader("Recent Handoffs", trailing: "Click to copy")
        let card = SurfaceCardView()
        for (idx, ho) in handoffs.prefix(8).enumerated() {
            card.addRow(makeHandoffRow(ho), divider: idx > 0, dividerInset: 44)
        }
        addFullWidth(card)
    }

    private func addFullWidth(_ view: NSView) {
        view.translatesAutoresizingMaskIntoConstraints = false
        contentStack.addArrangedSubview(view)
        view.widthAnchor.constraint(equalTo: contentStack.widthAnchor, constant: -24).isActive = true
    }

    private func addSpacer(_ height: CGFloat) {
        let v = NSView()
        v.translatesAutoresizingMaskIntoConstraints = false
        v.heightAnchor.constraint(equalToConstant: height).isActive = true
        contentStack.addArrangedSubview(v)
    }

    private func addSectionHeader(_ title: String, trailing: String? = nil) {
        let row = NSView()
        row.translatesAutoresizingMaskIntoConstraints = false

        let left = NSTextField(labelWithString: title.uppercased())
        left.translatesAutoresizingMaskIntoConstraints = false
        left.font = NSFont.systemFont(ofSize: 10, weight: .semibold)
        left.textColor = .tertiaryLabelColor
        row.addSubview(left)

        var constraints: [NSLayoutConstraint] = [
            left.leadingAnchor.constraint(equalTo: row.leadingAnchor, constant: 4),
            left.topAnchor.constraint(equalTo: row.topAnchor, constant: 2),
            left.bottomAnchor.constraint(equalTo: row.bottomAnchor, constant: -1)
        ]
        if let rightText = trailing, !rightText.isEmpty {
            let right = NSTextField(labelWithString: rightText)
            right.translatesAutoresizingMaskIntoConstraints = false
            right.font = NSFont.monospacedDigitSystemFont(ofSize: 10.5, weight: .regular)
            right.textColor = .tertiaryLabelColor
            row.addSubview(right)
            constraints.append(contentsOf: [
                right.trailingAnchor.constraint(equalTo: row.trailingAnchor, constant: -4),
                right.centerYAnchor.constraint(equalTo: left.centerYAnchor)
            ])
        }
        NSLayoutConstraint.activate(constraints)
        addFullWidth(row)
    }

    private func makeEmptyMessage(_ text: String) -> NSView {
        let lbl = NSTextField(wrappingLabelWithString: text)
        lbl.font = NSFont.systemFont(ofSize: 12, weight: .regular)
        lbl.textColor = .secondaryLabelColor
        let wrap = NSView()
        wrap.translatesAutoresizingMaskIntoConstraints = false
        lbl.translatesAutoresizingMaskIntoConstraints = false
        wrap.addSubview(lbl)
        NSLayoutConstraint.activate([
            lbl.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 6),
            lbl.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -6),
            lbl.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 10),
            lbl.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -10)
        ])
        return wrap
    }

    private func makeMutedCaption(_ text: String) -> NSView {
        let lbl = NSTextField(labelWithString: text)
        lbl.font = NSFont.systemFont(ofSize: 11, weight: .regular)
        lbl.textColor = .tertiaryLabelColor
        let wrap = NSView()
        wrap.translatesAutoresizingMaskIntoConstraints = false
        lbl.translatesAutoresizingMaskIntoConstraints = false
        wrap.addSubview(lbl)
        NSLayoutConstraint.activate([
            lbl.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 6),
            lbl.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 2),
            lbl.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -2)
        ])
        return wrap
    }

    private func makeCompactInfoRow(icon: String, left: String, right: String) -> NSView {
        let row = NSView()
        row.translatesAutoresizingMaskIntoConstraints = false
        let iv = NSImageView(image: makeSymbolIcon(icon, color: .secondaryLabelColor, size: 12) ?? NSImage())
        iv.translatesAutoresizingMaskIntoConstraints = false
        let l = NSTextField(labelWithString: radarLabel(left))
        l.translatesAutoresizingMaskIntoConstraints = false
        l.font = NSFont.systemFont(ofSize: 12, weight: .medium)
        l.textColor = .labelColor
        l.lineBreakMode = .byTruncatingTail
        let r = NSTextField(labelWithString: radarLabel(right))
        r.translatesAutoresizingMaskIntoConstraints = false
        r.font = NSFont.systemFont(ofSize: 11, weight: .regular)
        r.textColor = .secondaryLabelColor
        r.setContentHuggingPriority(.required, for: .horizontal)
        r.setContentCompressionResistancePriority(.required, for: .horizontal)

        row.addSubview(iv)
        row.addSubview(l)
        row.addSubview(r)
        NSLayoutConstraint.activate([
            iv.leadingAnchor.constraint(equalTo: row.leadingAnchor, constant: 12),
            iv.centerYAnchor.constraint(equalTo: row.centerYAnchor),
            iv.widthAnchor.constraint(equalToConstant: 14),
            iv.heightAnchor.constraint(equalToConstant: 14),
            l.leadingAnchor.constraint(equalTo: iv.trailingAnchor, constant: 8),
            l.topAnchor.constraint(equalTo: row.topAnchor, constant: 8),
            l.bottomAnchor.constraint(equalTo: row.bottomAnchor, constant: -8),
            r.leadingAnchor.constraint(greaterThanOrEqualTo: l.trailingAnchor, constant: 8),
            r.trailingAnchor.constraint(equalTo: row.trailingAnchor, constant: -12),
            r.centerYAnchor.constraint(equalTo: l.centerYAnchor)
        ])
        return row
    }

    private func makeAlertCard(
        title: String,
        subtitle: String,
        isError: Bool,
        targetPath: String,
        extraButtonTitle: String? = nil,
        extraAction: (() -> Void)? = nil
    ) -> NSView {
        let tint: NSColor = isError ? .systemRed : .systemOrange
        let card = SurfaceCardView(
            fill: tint.withAlphaComponent(0.095),
            border: tint.withAlphaComponent(0.24),
            radius: 10
        )

        let inner = NSView()
        inner.translatesAutoresizingMaskIntoConstraints = false

        let icon = NSImageView(image: makeSymbolIcon(isError ? "exclamationmark.circle.fill" : "exclamationmark.triangle.fill", color: tint, size: 15) ?? NSImage())
        icon.translatesAutoresizingMaskIntoConstraints = false

        let titleLbl = NSTextField(wrappingLabelWithString: radarLabel(title))
        titleLbl.translatesAutoresizingMaskIntoConstraints = false
        titleLbl.font = NSFont.systemFont(ofSize: 12, weight: .semibold)
        titleLbl.textColor = .labelColor
        titleLbl.maximumNumberOfLines = 2
        titleLbl.lineBreakMode = .byTruncatingMiddle

        let subLbl = NSTextField(wrappingLabelWithString: radarLabel(subtitle))
        subLbl.translatesAutoresizingMaskIntoConstraints = false
        subLbl.font = NSFont.systemFont(ofSize: 11, weight: .regular)
        subLbl.textColor = .secondaryLabelColor
        subLbl.maximumNumberOfLines = 2

        let btnRow = NSStackView()
        btnRow.translatesAutoresizingMaskIntoConstraints = false
        btnRow.orientation = .horizontal
        btnRow.spacing = 6

        if let extraTitle = extraButtonTitle, let act = extraAction {
            btnRow.addArrangedSubview(makeToolbarChip(title: extraTitle, icon: makeSymbolIcon("stethoscope", color: .labelColor, size: 11), onPress: act))
        } else {
            for editor in ClientIconLibrary.shared.installedEditors().prefix(2) {
                btnRow.addArrangedSubview(makeToolbarChip(
                    title: editor.name,
                    icon: ClientIconLibrary.shared.icon(for: editor.brand, size: 14),
                    onPress: { [weak self] in self?.actions?.popoverOpenPath(targetPath, inEditor: editor) }
                ))
            }
            btnRow.addArrangedSubview(makeToolbarChip(
                title: "Finder",
                icon: ClientIconLibrary.shared.icon(for: .finder, size: 14),
                onPress: { [weak self] in self?.actions?.popoverRevealInFinder(targetPath) }
            ))
        }

        inner.addSubview(icon)
        inner.addSubview(titleLbl)
        inner.addSubview(subLbl)
        inner.addSubview(btnRow)

        NSLayoutConstraint.activate([
            icon.leadingAnchor.constraint(equalTo: inner.leadingAnchor, constant: 12),
            icon.topAnchor.constraint(equalTo: inner.topAnchor, constant: 11),
            icon.widthAnchor.constraint(equalToConstant: 16),
            icon.heightAnchor.constraint(equalToConstant: 16),

            titleLbl.leadingAnchor.constraint(equalTo: icon.trailingAnchor, constant: 8),
            titleLbl.trailingAnchor.constraint(equalTo: inner.trailingAnchor, constant: -12),
            titleLbl.topAnchor.constraint(equalTo: inner.topAnchor, constant: 10),

            subLbl.leadingAnchor.constraint(equalTo: titleLbl.leadingAnchor),
            subLbl.trailingAnchor.constraint(equalTo: inner.trailingAnchor, constant: -12),
            subLbl.topAnchor.constraint(equalTo: titleLbl.bottomAnchor, constant: 2),

            btnRow.leadingAnchor.constraint(equalTo: titleLbl.leadingAnchor),
            btnRow.topAnchor.constraint(equalTo: subLbl.bottomAnchor, constant: 8),
            btnRow.bottomAnchor.constraint(equalTo: inner.bottomAnchor, constant: -10)
        ])

        card.addRow(inner)
        return card
    }

    private func makeSessionRowAndDrawer(_ row: [String: Any]) -> NSView {
        let agentId = row["agentId"] as? String ?? "agent"
        let clientRaw = row["client"] as? String ?? ""
        let brand = KithClientBrand.resolve(client: clientRaw, agentId: agentId)
        let repoName = row["repoName"] as? String ?? ""
        let checkout = row["checkout"] as? String ?? (row["repoRoot"] as? String ?? "")
        let taskTitle = row["taskTitle"] as? String ?? ""
        let lockedFiles = row["lockedFiles"] as? [String] ?? []
        let recentFiles = row["recentFiles"] as? [String] ?? []
        let lastSeenMs = (row["lastSeenAt"] as? NSNumber)?.int64Value ?? 0
        let relTime = radarRelativeTime(epochMs: lastSeenMs)
        let isExpanded = expandedSessions.contains(agentId)

        var fileItems: [(path: String, locked: Bool)] = []
        var seenPaths = Set<String>()
        for f in lockedFiles {
            if seenPaths.insert(f).inserted { fileItems.append((f, true)) }
        }
        for f in recentFiles {
            if seenPaths.insert(f).inserted { fileItems.append((f, false)) }
        }

        let subtitle: String = {
            if !taskTitle.isEmpty {
                return lockedFiles.isEmpty ? taskTitle : "\(taskTitle) · \(lockedFiles.count) locked"
            }
            if !lockedFiles.isEmpty {
                let first = URL(fileURLWithPath: lockedFiles[0]).lastPathComponent
                let extra = lockedFiles.count > 1 ? " +\(lockedFiles.count - 1) more" : ""
                return "\(first)\(extra) · \(lockedFiles.count) lock\(lockedFiles.count == 1 ? "" : "s")"
            }
            if !recentFiles.isEmpty {
                let first = URL(fileURLWithPath: recentFiles[0]).lastPathComponent
                return "Editing \(first)"
            }
            return "Active"
        }()

        let wrapper = NSStackView()
        wrapper.translatesAutoresizingMaskIntoConstraints = false
        wrapper.orientation = .vertical
        wrapper.alignment = .leading
        wrapper.spacing = 0

        let mainRow = HoverRowView()
        mainRow.translatesAutoresizingMaskIntoConstraints = false
        mainRow.onClick = { [weak self] in
            guard let self = self else { return }
            if self.expandedSessions.contains(agentId) {
                self.expandedSessions.remove(agentId)
            } else {
                self.expandedSessions.insert(agentId)
            }
            self.render()
        }

        let logoView = NSImageView(image: ClientIconLibrary.shared.icon(for: brand, size: 26))
        logoView.translatesAutoresizingMaskIntoConstraints = false
        logoView.imageScaling = .scaleProportionallyUpOrDown

        let titleAttr = NSMutableAttributedString(
            string: brand.displayName,
            attributes: [.font: NSFont.systemFont(ofSize: 12.5, weight: .semibold), .foregroundColor: NSColor.labelColor]
        )
        if !repoName.isEmpty {
            titleAttr.append(NSAttributedString(
                string: " · \(repoName)",
                attributes: [.font: NSFont.systemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.secondaryLabelColor]
            ))
        }
        let titleLbl = NSTextField(labelWithAttributedString: titleAttr)
        titleLbl.translatesAutoresizingMaskIntoConstraints = false
        titleLbl.lineBreakMode = .byTruncatingTail

        let subLbl = NSTextField(labelWithString: radarLabel(subtitle))
        subLbl.translatesAutoresizingMaskIntoConstraints = false
        subLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .regular)
        subLbl.textColor = .secondaryLabelColor
        subLbl.lineBreakMode = .byTruncatingTail

        let timeLbl = NSTextField(labelWithString: relTime)
        timeLbl.translatesAutoresizingMaskIntoConstraints = false
        timeLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 10.5, weight: .regular)
        timeLbl.textColor = .tertiaryLabelColor
        timeLbl.setContentHuggingPriority(.required, for: .horizontal)
        timeLbl.setContentCompressionResistancePriority(.required, for: .horizontal)

        // Hover-revealed Release button keeps the resting row clean and uncluttered.
        let releaseBtn = ActionButton()
        releaseBtn.translatesAutoresizingMaskIntoConstraints = false
        releaseBtn.setStyledTitle("Release", normalColor: .secondaryLabelColor, hoverColor: .systemRed, size: 10.5, weight: .medium)
        releaseBtn.normalFill = NSColor.labelColor.withAlphaComponent(0.07)
        releaseBtn.hoverFill = NSColor.systemRed.withAlphaComponent(0.14)
        releaseBtn.cornerRadius = 5
        releaseBtn.horizontalPad = 7
        releaseBtn.toolTip = "Release session and file locks"
        releaseBtn.isHidden = true
        releaseBtn.onPress = { [weak self] in
            self?.actions?.popoverReleaseSession(repoPath: checkout, sessionId: agentId)
        }

        mainRow.onHoverChange = { hovered in
            releaseBtn.isHidden = !hovered
            timeLbl.isHidden = hovered
        }

        let chevron = NSImageView(image: makeSymbolIcon(isExpanded ? "chevron.down" : "chevron.right", color: .tertiaryLabelColor, size: 9.5, weight: .semibold) ?? NSImage())
        chevron.translatesAutoresizingMaskIntoConstraints = false

        mainRow.addSubview(logoView)
        mainRow.addSubview(titleLbl)
        mainRow.addSubview(subLbl)
        mainRow.addSubview(timeLbl)
        mainRow.addSubview(releaseBtn)
        mainRow.addSubview(chevron)

        NSLayoutConstraint.activate([
            logoView.leadingAnchor.constraint(equalTo: mainRow.leadingAnchor, constant: 11),
            logoView.centerYAnchor.constraint(equalTo: mainRow.centerYAnchor),
            logoView.widthAnchor.constraint(equalToConstant: 26),
            logoView.heightAnchor.constraint(equalToConstant: 26),

            titleLbl.leadingAnchor.constraint(equalTo: logoView.trailingAnchor, constant: 9),
            titleLbl.topAnchor.constraint(equalTo: mainRow.topAnchor, constant: 9),
            titleLbl.trailingAnchor.constraint(lessThanOrEqualTo: timeLbl.leadingAnchor, constant: -8),
            titleLbl.trailingAnchor.constraint(lessThanOrEqualTo: releaseBtn.leadingAnchor, constant: -6),

            subLbl.leadingAnchor.constraint(equalTo: titleLbl.leadingAnchor),
            subLbl.topAnchor.constraint(equalTo: titleLbl.bottomAnchor, constant: 2),
            subLbl.bottomAnchor.constraint(equalTo: mainRow.bottomAnchor, constant: -9),
            subLbl.trailingAnchor.constraint(lessThanOrEqualTo: releaseBtn.leadingAnchor, constant: -8),

            chevron.trailingAnchor.constraint(equalTo: mainRow.trailingAnchor, constant: -11),
            chevron.centerYAnchor.constraint(equalTo: mainRow.centerYAnchor),
            chevron.widthAnchor.constraint(equalToConstant: 10),
            chevron.heightAnchor.constraint(equalToConstant: 10),

            timeLbl.trailingAnchor.constraint(equalTo: chevron.leadingAnchor, constant: -7),
            timeLbl.centerYAnchor.constraint(equalTo: titleLbl.centerYAnchor),

            releaseBtn.trailingAnchor.constraint(equalTo: chevron.leadingAnchor, constant: -6),
            releaseBtn.centerYAnchor.constraint(equalTo: mainRow.centerYAnchor),
            releaseBtn.heightAnchor.constraint(equalToConstant: 21)
        ])

        wrapper.addArrangedSubview(mainRow)
        mainRow.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true

        if isExpanded {
            let well = DrawerWellView()
            if fileItems.isEmpty {
                let empty = NSTextField(labelWithString: "No active file locks.")
                empty.font = NSFont.systemFont(ofSize: 11)
                empty.textColor = .tertiaryLabelColor
                well.addItem(empty)
            } else {
                for item in fileItems.prefix(6) {
                    let fullPath = (checkout as NSString).appendingPathComponent(item.path)
                    well.addItem(makeClickableFileRow(
                        relPath: item.path,
                        fullPath: fullPath,
                        badge: item.locked ? nil : "·",
                        isLocked: item.locked
                    ))
                }
                if fileItems.count > 6 {
                    let more = NSTextField(labelWithString: "+\(fileItems.count - 6) more locked files")
                    more.font = NSFont.systemFont(ofSize: 10.5)
                    more.textColor = .tertiaryLabelColor
                    let wrap = NSView()
                    wrap.translatesAutoresizingMaskIntoConstraints = false
                    more.translatesAutoresizingMaskIntoConstraints = false
                    wrap.addSubview(more)
                    NSLayoutConstraint.activate([
                        more.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 25),
                        more.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 3),
                        more.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -1)
                    ])
                    well.addItem(wrap)
                }
            }
            wrapper.addArrangedSubview(well)
            well.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true
        }
        return wrapper
    }

    private func makeRepoRowAndDrawer(_ repo: [String: Any]) -> NSView {
        let name = repo["name"] as? String ?? "repo"
        let path = repo["path"] as? String ?? ""
        let branch = repo["branch"] as? String ?? "main"
        let dirtyCount = repo["dirtyCount"] as? Int ?? 0
        let locksCount = repo["locksCount"] as? Int ?? 0
        let sessionClients = repo["sessionClients"] as? [String] ?? []
        let dirtyFiles = repo["dirtyFiles"] as? [[String: Any]] ?? []
        let lockedSet = Set(repo["lockedFiles"] as? [String] ?? [])
        let isExpanded = expandedRepos.contains(path)

        let wrapper = NSStackView()
        wrapper.translatesAutoresizingMaskIntoConstraints = false
        wrapper.orientation = .vertical
        wrapper.alignment = .leading
        wrapper.spacing = 0

        let mainRow = HoverRowView()
        mainRow.translatesAutoresizingMaskIntoConstraints = false
        mainRow.onClick = { [weak self] in
            guard let self = self else { return }
            if self.expandedRepos.contains(path) {
                self.expandedRepos.remove(path)
            } else {
                self.expandedRepos.insert(path)
            }
            self.render()
        }

        let nameLbl = NSTextField(labelWithString: radarLabel(name))
        nameLbl.translatesAutoresizingMaskIntoConstraints = false
        nameLbl.font = NSFont.systemFont(ofSize: 12.5, weight: .medium)
        nameLbl.textColor = .labelColor
        nameLbl.lineBreakMode = .byTruncatingTail

        let branchLbl = NSTextField(labelWithString: radarLabel(branch))
        branchLbl.translatesAutoresizingMaskIntoConstraints = false
        branchLbl.font = NSFont.monospacedSystemFont(ofSize: 10.5, weight: .regular)
        branchLbl.textColor = .tertiaryLabelColor
        branchLbl.lineBreakMode = .byTruncatingTail
        branchLbl.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)

        // Deduplicated real client brand icons active in this repo.
        var uniqueBrands: [KithClientBrand] = []
        for c in sessionClients {
            let b = KithClientBrand.resolve(client: c)
            if !uniqueBrands.contains(b) { uniqueBrands.append(b) }
        }
        let logoStack = NSStackView()
        logoStack.translatesAutoresizingMaskIntoConstraints = false
        logoStack.orientation = .horizontal
        logoStack.spacing = 3
        for b in uniqueBrands.prefix(3) {
            let iv = NSImageView(image: ClientIconLibrary.shared.icon(for: b, size: 17))
            iv.translatesAutoresizingMaskIntoConstraints = false
            iv.toolTip = "\(b.displayName) active in \(name)"
            NSLayoutConstraint.activate([
                iv.widthAnchor.constraint(equalToConstant: 17),
                iv.heightAnchor.constraint(equalToConstant: 17)
            ])
            logoStack.addArrangedSubview(iv)
        }

        let countText: String = {
            if dirtyCount > 0 {
                return "\(dirtyCount) changed"
            }
            if locksCount > 0 {
                return "\(locksCount) locked"
            }
            return "Clean"
        }()
        let countLbl = NSTextField(labelWithString: countText)
        countLbl.translatesAutoresizingMaskIntoConstraints = false
        countLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .regular)
        countLbl.textColor = dirtyCount > 0 ? .secondaryLabelColor : .tertiaryLabelColor
        countLbl.setContentHuggingPriority(.required, for: .horizontal)
        countLbl.setContentCompressionResistancePriority(.required, for: .horizontal)

        let chevron = NSImageView(image: makeSymbolIcon(isExpanded ? "chevron.down" : "chevron.right", color: .tertiaryLabelColor, size: 9.5, weight: .semibold) ?? NSImage())
        chevron.translatesAutoresizingMaskIntoConstraints = false

        mainRow.addSubview(nameLbl)
        mainRow.addSubview(branchLbl)
        mainRow.addSubview(logoStack)
        mainRow.addSubview(countLbl)
        mainRow.addSubview(chevron)

        NSLayoutConstraint.activate([
            nameLbl.leadingAnchor.constraint(equalTo: mainRow.leadingAnchor, constant: 12),
            nameLbl.topAnchor.constraint(equalTo: mainRow.topAnchor, constant: 9),
            nameLbl.bottomAnchor.constraint(equalTo: mainRow.bottomAnchor, constant: -9),

            branchLbl.leadingAnchor.constraint(equalTo: nameLbl.trailingAnchor, constant: 6),
            branchLbl.centerYAnchor.constraint(equalTo: nameLbl.centerYAnchor, constant: 0.5),

            logoStack.leadingAnchor.constraint(greaterThanOrEqualTo: branchLbl.trailingAnchor, constant: 8),
            logoStack.centerYAnchor.constraint(equalTo: nameLbl.centerYAnchor),

            countLbl.leadingAnchor.constraint(equalTo: logoStack.trailingAnchor, constant: uniqueBrands.isEmpty ? 0 : 7),
            countLbl.centerYAnchor.constraint(equalTo: nameLbl.centerYAnchor),

            chevron.leadingAnchor.constraint(equalTo: countLbl.trailingAnchor, constant: 7),
            chevron.trailingAnchor.constraint(equalTo: mainRow.trailingAnchor, constant: -11),
            chevron.centerYAnchor.constraint(equalTo: nameLbl.centerYAnchor),
            chevron.widthAnchor.constraint(equalToConstant: 10),
            chevron.heightAnchor.constraint(equalToConstant: 10)
        ])

        wrapper.addArrangedSubview(mainRow)
        mainRow.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true

        if isExpanded {
            let well = DrawerWellView()

            // Crisp single-line quick-open bar that never overflows horizontally.
            let bar = NSView()
            bar.translatesAutoresizingMaskIntoConstraints = false
            let leftTools = NSStackView()
            leftTools.translatesAutoresizingMaskIntoConstraints = false
            leftTools.orientation = .horizontal
            leftTools.spacing = 4

            for editor in ClientIconLibrary.shared.installedEditors().prefix(2) {
                leftTools.addArrangedSubview(makeToolbarChip(
                    title: editor.name,
                    icon: ClientIconLibrary.shared.icon(for: editor.brand, size: 14),
                    onPress: { [weak self] in self?.actions?.popoverOpenPath(path, inEditor: editor) }
                ))
            }
            leftTools.addArrangedSubview(makeToolbarIconChip(
                icon: ClientIconLibrary.shared.icon(for: .terminal, size: 14),
                tooltip: "Open \(name) in Terminal",
                onPress: { [weak self] in self?.actions?.popoverOpenInTerminal(path) }
            ))
            leftTools.addArrangedSubview(makeToolbarIconChip(
                icon: ClientIconLibrary.shared.icon(for: .finder, size: 14),
                tooltip: "Reveal \(name) in Finder",
                onPress: { [weak self] in self?.actions?.popoverRevealInFinder(path) }
            ))

            bar.addSubview(leftTools)
            var barConstraints: [NSLayoutConstraint] = [
                leftTools.leadingAnchor.constraint(equalTo: bar.leadingAnchor),
                leftTools.topAnchor.constraint(equalTo: bar.topAnchor),
                leftTools.bottomAnchor.constraint(equalTo: bar.bottomAnchor)
            ]

            if radarCanonicalPath(path) != radarCanonicalPath(snapshot?.watchDir ?? "") {
                let focusBtn = ActionButton()
                focusBtn.translatesAutoresizingMaskIntoConstraints = false
                focusBtn.setStyledTitle("Focus", normalColor: .secondaryLabelColor, hoverColor: .labelColor, size: 10.5, weight: .medium)
                focusBtn.cornerRadius = 5
                focusBtn.horizontalPad = 7
                focusBtn.toolTip = "Watch only \(name)"
                focusBtn.onPress = { [weak self] in self?.actions?.popoverSelectWorkspace(path) }
                bar.addSubview(focusBtn)
                barConstraints.append(contentsOf: [
                    focusBtn.trailingAnchor.constraint(equalTo: bar.trailingAnchor),
                    focusBtn.centerYAnchor.constraint(equalTo: leftTools.centerYAnchor),
                    focusBtn.heightAnchor.constraint(equalToConstant: 22)
                ])
            }
            NSLayoutConstraint.activate(barConstraints)
            well.addItem(bar)

            let barSpacer = NSView()
            barSpacer.translatesAutoresizingMaskIntoConstraints = false
            barSpacer.heightAnchor.constraint(equalToConstant: 3).isActive = true
            well.addItem(barSpacer)

            if !dirtyFiles.isEmpty {
                for df in dirtyFiles.prefix(6) {
                    let rel = df["path"] as? String ?? ""
                    let st = df["status"] as? String ?? "M"
                    let full = (path as NSString).appendingPathComponent(rel)
                    well.addItem(makeClickableFileRow(
                        relPath: rel,
                        fullPath: full,
                        badge: st,
                        isLocked: lockedSet.contains(rel)
                    ))
                }
                if dirtyCount > 6 {
                    let more = NSTextField(labelWithString: "+\(dirtyCount - 6) more changed files")
                    more.font = NSFont.systemFont(ofSize: 10.5)
                    more.textColor = .tertiaryLabelColor
                    let wrap = NSView()
                    wrap.translatesAutoresizingMaskIntoConstraints = false
                    more.translatesAutoresizingMaskIntoConstraints = false
                    wrap.addSubview(more)
                    NSLayoutConstraint.activate([
                        more.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 24),
                        more.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 3),
                        more.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -1)
                    ])
                    well.addItem(wrap)
                }
            } else {
                let cleanLbl = NSTextField(labelWithString: "Working tree clean.")
                cleanLbl.font = NSFont.systemFont(ofSize: 11)
                cleanLbl.textColor = .tertiaryLabelColor
                well.addItem(cleanLbl)
            }

            wrapper.addArrangedSubview(well)
            well.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true
        }
        return wrapper
    }

    private func makeCleanReposToggle(_ cleanRepos: [[String: Any]]) -> NSView {
        let wrapper = NSStackView()
        wrapper.translatesAutoresizingMaskIntoConstraints = false
        wrapper.orientation = .vertical
        wrapper.alignment = .leading
        wrapper.spacing = 0

        let names = cleanRepos.compactMap { $0["name"] as? String }
        let preview = names.prefix(3).joined(separator: ", ") + (names.count > 3 ? ", ..." : "")

        let toggleRow = HoverRowView()
        toggleRow.translatesAutoresizingMaskIntoConstraints = false
        toggleRow.onClick = { [weak self] in
            self?.showCleanRepos.toggle()
            self?.render()
        }

        let lbl = NSTextField(labelWithString: "Clean (\(cleanRepos.count)): \(preview)")
        lbl.translatesAutoresizingMaskIntoConstraints = false
        lbl.font = NSFont.systemFont(ofSize: 11.5, weight: .regular)
        lbl.textColor = .tertiaryLabelColor
        lbl.lineBreakMode = .byTruncatingTail

        let chevron = NSImageView(image: makeSymbolIcon(showCleanRepos ? "chevron.down" : "chevron.right", color: .tertiaryLabelColor, size: 9, weight: .semibold) ?? NSImage())
        chevron.translatesAutoresizingMaskIntoConstraints = false

        toggleRow.addSubview(lbl)
        toggleRow.addSubview(chevron)
        NSLayoutConstraint.activate([
            lbl.leadingAnchor.constraint(equalTo: toggleRow.leadingAnchor, constant: 12),
            lbl.topAnchor.constraint(equalTo: toggleRow.topAnchor, constant: 8),
            lbl.bottomAnchor.constraint(equalTo: toggleRow.bottomAnchor, constant: -8),
            chevron.leadingAnchor.constraint(greaterThanOrEqualTo: lbl.trailingAnchor, constant: 8),
            chevron.trailingAnchor.constraint(equalTo: toggleRow.trailingAnchor, constant: -11),
            chevron.centerYAnchor.constraint(equalTo: lbl.centerYAnchor),
            chevron.widthAnchor.constraint(equalToConstant: 10),
            chevron.heightAnchor.constraint(equalToConstant: 10)
        ])

        wrapper.addArrangedSubview(toggleRow)
        toggleRow.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true

        if showCleanRepos {
            for r in cleanRepos {
                let row = makeRepoRowAndDrawer(r)
                wrapper.addArrangedSubview(row)
                row.widthAnchor.constraint(equalTo: wrapper.widthAnchor).isActive = true
            }
        }
        return wrapper
    }

    /// Clean file row: filename is NEVER mangled, directory truncates gently,
    /// and secondary editor icons appear ONLY on hover so the list stays razor-clean.
    private func makeClickableFileRow(relPath: String, fullPath: String, badge: String?, isLocked: Bool) -> NSView {
        let editors = ClientIconLibrary.shared.installedEditors()
        let primaryEditor = editors.first
        let secondaryEditor = editors.count > 1 ? editors[1] : nil

        let row = HoverRowView()
        row.translatesAutoresizingMaskIntoConstraints = false
        row.cornerRadius = 5
        row.toolTip = "\(relPath)\nClick to open in \(primaryEditor?.name ?? "Editor")"
        row.onClick = { [weak self] in
            self?.actions?.popoverOpenPath(fullPath, inEditor: primaryEditor)
        }

        let leadingView: NSView
        if isLocked {
            let iv = NSImageView(image: makeSymbolIcon("lock.fill", color: .secondaryLabelColor, size: 9.5) ?? NSImage())
            iv.translatesAutoresizingMaskIntoConstraints = false
            NSLayoutConstraint.activate([
                iv.widthAnchor.constraint(equalToConstant: 16),
                iv.heightAnchor.constraint(equalToConstant: 12)
            ])
            leadingView = iv
        } else {
            let code = badge == "??" ? "U" : (badge ?? "M")
            let tag = NSTextField(labelWithString: code)
            tag.translatesAutoresizingMaskIntoConstraints = false
            tag.font = NSFont.monospacedSystemFont(ofSize: 9.5, weight: .semibold)
            tag.alignment = .center
            if code == "D" {
                tag.textColor = .systemRed
            } else if code == "A" || code == "U" {
                tag.textColor = .secondaryLabelColor
            } else {
                tag.textColor = .tertiaryLabelColor
            }
            NSLayoutConstraint.activate([tag.widthAnchor.constraint(equalToConstant: 16)])
            leadingView = tag
        }

        let trimmed = relPath.hasSuffix("/") ? String(relPath.dropLast()) : relPath
        let fileName = URL(fileURLWithPath: trimmed).lastPathComponent + (relPath.hasSuffix("/") ? "/" : "")
        let dirPart = (trimmed as NSString).deletingLastPathComponent

        let fileLbl = NSTextField(labelWithString: fileName)
        fileLbl.translatesAutoresizingMaskIntoConstraints = false
        fileLbl.font = NSFont.systemFont(ofSize: 11.5, weight: .medium)
        fileLbl.textColor = .labelColor
        fileLbl.lineBreakMode = .byTruncatingTail
        fileLbl.setContentCompressionResistancePriority(.required, for: .horizontal)
        fileLbl.setContentHuggingPriority(.required, for: .horizontal)

        let dirLbl = NSTextField(labelWithString: (dirPart.isEmpty || dirPart == ".") ? "" : dirPart)
        dirLbl.translatesAutoresizingMaskIntoConstraints = false
        dirLbl.font = NSFont.systemFont(ofSize: 10.5, weight: .regular)
        dirLbl.textColor = .tertiaryLabelColor
        dirLbl.lineBreakMode = .byTruncatingHead
        dirLbl.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)

        row.addSubview(leadingView)
        row.addSubview(fileLbl)
        row.addSubview(dirLbl)

        var constraints: [NSLayoutConstraint] = [
            leadingView.leadingAnchor.constraint(equalTo: row.leadingAnchor, constant: 4),
            leadingView.centerYAnchor.constraint(equalTo: row.centerYAnchor),
            fileLbl.leadingAnchor.constraint(equalTo: leadingView.trailingAnchor, constant: 5),
            fileLbl.topAnchor.constraint(equalTo: row.topAnchor, constant: 4),
            fileLbl.bottomAnchor.constraint(equalTo: row.bottomAnchor, constant: -4),
            dirLbl.leadingAnchor.constraint(equalTo: fileLbl.trailingAnchor, constant: 6),
            dirLbl.centerYAnchor.constraint(equalTo: fileLbl.centerYAnchor)
        ]

        if let sec = secondaryEditor {
            let secBtn = ActionButton()
            secBtn.translatesAutoresizingMaskIntoConstraints = false
            secBtn.image = ClientIconLibrary.shared.icon(for: sec.brand, size: 14)
            secBtn.toolTip = "Open in \(sec.name)"
            secBtn.cornerRadius = 4
            secBtn.isHidden = true
            secBtn.onPress = { [weak self] in
                self?.actions?.popoverOpenPath(fullPath, inEditor: sec)
            }
            row.onHoverChange = { hovered in
                secBtn.isHidden = !hovered
            }
            row.addSubview(secBtn)
            constraints.append(contentsOf: [
                dirLbl.trailingAnchor.constraint(lessThanOrEqualTo: secBtn.leadingAnchor, constant: -6),
                secBtn.trailingAnchor.constraint(equalTo: row.trailingAnchor, constant: -4),
                secBtn.centerYAnchor.constraint(equalTo: row.centerYAnchor),
                secBtn.widthAnchor.constraint(equalToConstant: 20),
                secBtn.heightAnchor.constraint(equalToConstant: 18)
            ])
        } else {
            constraints.append(dirLbl.trailingAnchor.constraint(lessThanOrEqualTo: row.trailingAnchor, constant: -6))
        }

        NSLayoutConstraint.activate(constraints)
        return row
    }

    private func cleanHandoffSummary(_ raw: String) -> String {
        let singleLine = raw.replacingOccurrences(of: "\n", with: " ")
            .replacingOccurrences(of: "  ", with: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        // Trim repetitive auto-generated boilerplate suffix so real context stays readable.
        if let r = singleLine.range(of: " The agent wrote no handoff note;") {
            return String(singleLine[..<r.lowerBound])
        }
        return singleLine
    }

    private func makeHandoffRow(_ ho: [String: Any]) -> NSView {
        let hoId = ho["id"] as? String ?? UUID().uuidString
        let kind = ho["kind"] as? String ?? "note"
        let rawSummary = ho["summary"] as? String ?? ""
        let summary = cleanHandoffSummary(rawSummary)
        let repoName = ho["repoName"] as? String ?? ""
        let client = ho["client"] as? String
        let sessionId = ho["sessionId"] as? String
        let createdMs = (ho["createdAt"] as? NSNumber)?.int64Value ?? 0
        let brand = KithClientBrand.resolve(client: client, agentId: sessionId)
        let isCopied = copiedHandoffId == hoId

        let row = HoverRowView()
        row.translatesAutoresizingMaskIntoConstraints = false
        row.toolTip = "Click to copy full handoff note"
        row.onClick = { [weak self] in
            guard let self = self else { return }
            self.actions?.popoverCopyText(rawSummary)
            self.copiedHandoffId = hoId
            self.render()
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.4) { [weak self] in
                if self?.copiedHandoffId == hoId {
                    self?.copiedHandoffId = nil
                    self?.render()
                }
            }
        }

        let logoView = NSImageView(image: ClientIconLibrary.shared.icon(for: brand, size: 22))
        logoView.translatesAutoresizingMaskIntoConstraints = false
        logoView.imageScaling = .scaleProportionallyUpOrDown

        let metaAttr = NSMutableAttributedString(
            string: brand.displayName,
            attributes: [.font: NSFont.systemFont(ofSize: 11.5, weight: .semibold), .foregroundColor: NSColor.labelColor]
        )
        let extraMeta = [repoName, kind].filter { !$0.isEmpty }.joined(separator: " · ")
        if !extraMeta.isEmpty {
            metaAttr.append(NSAttributedString(
                string: " · \(extraMeta)",
                attributes: [.font: NSFont.systemFont(ofSize: 11, weight: .regular), .foregroundColor: NSColor.secondaryLabelColor]
            ))
        }
        let metaLbl = NSTextField(labelWithAttributedString: metaAttr)
        metaLbl.translatesAutoresizingMaskIntoConstraints = false
        metaLbl.lineBreakMode = .byTruncatingTail

        let rightText = isCopied ? "Copied" : radarRelativeTime(epochMs: createdMs)
        let rightLbl = NSTextField(labelWithString: rightText)
        rightLbl.translatesAutoresizingMaskIntoConstraints = false
        rightLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 10.5, weight: isCopied ? .semibold : .regular)
        rightLbl.textColor = isCopied ? .labelColor : .tertiaryLabelColor
        rightLbl.setContentHuggingPriority(.required, for: .horizontal)
        rightLbl.setContentCompressionResistancePriority(.required, for: .horizontal)

        let bodyLbl = NSTextField(wrappingLabelWithString: summary)
        bodyLbl.translatesAutoresizingMaskIntoConstraints = false
        bodyLbl.font = NSFont.systemFont(ofSize: 11.5, weight: .regular)
        bodyLbl.textColor = .secondaryLabelColor
        bodyLbl.usesSingleLineMode = false
        bodyLbl.cell?.wraps = true
        bodyLbl.cell?.isScrollable = false
        bodyLbl.maximumNumberOfLines = 2
        bodyLbl.lineBreakMode = .byTruncatingTail
        bodyLbl.preferredMaxLayoutWidth = popoverWidth - 78
        bodyLbl.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)

        row.addSubview(logoView)
        row.addSubview(metaLbl)
        row.addSubview(rightLbl)
        row.addSubview(bodyLbl)

        NSLayoutConstraint.activate([
            logoView.leadingAnchor.constraint(equalTo: row.leadingAnchor, constant: 11),
            logoView.topAnchor.constraint(equalTo: row.topAnchor, constant: 10),
            logoView.widthAnchor.constraint(equalToConstant: 22),
            logoView.heightAnchor.constraint(equalToConstant: 22),

            metaLbl.leadingAnchor.constraint(equalTo: logoView.trailingAnchor, constant: 9),
            metaLbl.topAnchor.constraint(equalTo: row.topAnchor, constant: 9),

            rightLbl.leadingAnchor.constraint(greaterThanOrEqualTo: metaLbl.trailingAnchor, constant: 8),
            rightLbl.trailingAnchor.constraint(equalTo: row.trailingAnchor, constant: -11),
            rightLbl.centerYAnchor.constraint(equalTo: metaLbl.centerYAnchor),

            bodyLbl.leadingAnchor.constraint(equalTo: metaLbl.leadingAnchor),
            bodyLbl.trailingAnchor.constraint(equalTo: row.trailingAnchor, constant: -11),
            bodyLbl.topAnchor.constraint(equalTo: metaLbl.bottomAnchor, constant: 2),
            bodyLbl.bottomAnchor.constraint(equalTo: row.bottomAnchor, constant: -10)
        ])
        return row
    }

    private func makeToolbarChip(title: String, icon: NSImage?, onPress: @escaping () -> Void) -> ActionButton {
        let btn = ActionButton()
        btn.translatesAutoresizingMaskIntoConstraints = false
        btn.setStyledTitle(" \(title)", normalColor: .labelColor, hoverColor: .labelColor, size: 11, weight: .medium)
        btn.image = icon
        btn.imagePosition = .imageLeading
        btn.imageHugsTitle = true
        btn.normalFill = NSColor.labelColor.withAlphaComponent(0.06)
        btn.hoverFill = NSColor.labelColor.withAlphaComponent(0.12)
        btn.cornerRadius = 5.5
        btn.horizontalPad = 7
        btn.onPress = onPress
        NSLayoutConstraint.activate([btn.heightAnchor.constraint(equalToConstant: 23)])
        return btn
    }

    private func makeToolbarIconChip(icon: NSImage?, tooltip: String, onPress: @escaping () -> Void) -> ActionButton {
        let btn = ActionButton()
        btn.translatesAutoresizingMaskIntoConstraints = false
        btn.image = icon
        btn.toolTip = tooltip
        btn.normalFill = NSColor.labelColor.withAlphaComponent(0.06)
        btn.hoverFill = NSColor.labelColor.withAlphaComponent(0.12)
        btn.cornerRadius = 5.5
        btn.onPress = onPress
        NSLayoutConstraint.activate([
            btn.widthAnchor.constraint(equalToConstant: 25),
            btn.heightAnchor.constraint(equalToConstant: 23)
        ])
        return btn
    }
}
