import AppKit
import Foundation

// Official Kith folded-K mark from assets/brand/mark.svg (viewBox 0 0 100 100).
// Menu bar uses monochrome template mode; popover header uses brand emerald (#09624F and #22C55E).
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

func makeSymbolIcon(_ name: String, color: NSColor? = nil, size: CGFloat = 13.0, weight: NSFont.Weight = .medium) -> NSImage? {
    let config = NSImage.SymbolConfiguration(pointSize: size, weight: weight)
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

enum KithClientBrand: String {
    case claude
    case gemini
    case cursor
    case antigravity
    case codex
    case devin
    case opencode
    case vscode
    case grok
    case terminal
    case finder
    case generic

    static func resolve(client: String?, agentId: String? = nil) -> KithClientBrand {
        let joined = "\(client ?? "") \(agentId ?? "")".lowercased()
        if joined.contains("claude") { return .claude }
        if joined.contains("antigravity") || joined.contains("agy") { return .antigravity }
        if joined.contains("gemini") { return .gemini }
        if joined.contains("cursor") { return .cursor }
        if joined.contains("codex") || joined.contains("openai") || joined.contains("chatgpt") { return .codex }
        if joined.contains("devin") { return .devin }
        if joined.contains("opencode") { return .opencode }
        if joined.contains("vscode") || joined.contains("visual studio") || joined.contains("copilot") { return .vscode }
        if joined.contains("grok") { return .grok }
        if joined.contains("terminal") || joined.contains("cli") { return .terminal }
        return .generic
    }

    var displayName: String {
        switch self {
        case .claude: return "Claude"
        case .gemini: return "Gemini"
        case .cursor: return "Cursor"
        case .antigravity: return "Antigravity"
        case .codex: return "Codex"
        case .devin: return "Devin"
        case .opencode: return "OpenCode"
        case .vscode: return "VS Code"
        case .grok: return "Grok"
        case .terminal: return "Terminal"
        case .finder: return "Finder"
        case .generic: return "Agent"
        }
    }

    var appBundleCandidates: [String] {
        let homeApps = (NSHomeDirectory() as NSString).appendingPathComponent("Applications")
        let names: [String]
        switch self {
        case .claude: names = ["Claude.app"]
        case .gemini: names = ["Gemini.app"]
        case .cursor: names = ["Cursor.app"]
        case .antigravity: names = ["Antigravity.app"]
        case .codex: names = ["Codex.app", "ChatGPT.app"]
        case .devin: names = ["Devin.app"]
        case .opencode: names = ["OpenCode.app"]
        case .vscode: names = ["Visual Studio Code.app", "Visual Studio Code - Insiders.app"]
        case .grok: names = ["Grok.app", "Grok Bot.app"]
        case .terminal: return ["/System/Applications/Utilities/Terminal.app"]
        case .finder: return ["/System/Library/CoreServices/Finder.app"]
        case .generic: return []
        }
        var out: [String] = []
        for n in names {
            out.append("/Applications/\(n)")
            out.append((homeApps as NSString).appendingPathComponent(n))
        }
        return out
    }
}

struct InstalledEditor {
    let brand: KithClientBrand
    let name: String
    let appPath: String
    let cliPath: String?
}

final class ClientIconLibrary {
    static let shared = ClientIconLibrary()
    private var cache: [String: NSImage] = [:]
    private var cachedEditors: [InstalledEditor]?

    func installedEditors() -> [InstalledEditor] {
        if let existing = cachedEditors { return existing }
        let fm = FileManager.default
        let candidates: [(KithClientBrand, String, [String])] = [
            (.cursor, "Cursor", ["/Applications/Cursor.app/Contents/Resources/app/bin/cursor", "/usr/local/bin/cursor"]),
            (.antigravity, "Antigravity", ["/Applications/Antigravity.app/Contents/Resources/app/bin/antigravity", "/Applications/Antigravity.app/Contents/Resources/app/bin/agy", "/opt/homebrew/bin/agy", "/usr/local/bin/agy"]),
            (.vscode, "VS Code", ["/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code", "/usr/local/bin/code"])
        ]
        var found: [InstalledEditor] = []
        for (brand, name, cliPaths) in candidates {
            if let appPath = brand.appBundleCandidates.first(where: { fm.fileExists(atPath: $0) }) {
                let cli = cliPaths.first(where: { fm.isExecutableFile(atPath: $0) })
                found.append(InstalledEditor(brand: brand, name: name, appPath: appPath, cliPath: cli))
            }
        }
        cachedEditors = found
        return found
    }

    func icon(for brand: KithClientBrand, size: CGFloat = 20) -> NSImage {
        let key = "\(brand.rawValue):\(Int(size * 10))"
        if let cached = cache[key] { return cached }
        let img = buildIcon(for: brand, size: size)
        cache[key] = img
        return img
    }

    func icon(client: String?, agentId: String? = nil, size: CGFloat = 20) -> NSImage {
        return icon(for: KithClientBrand.resolve(client: client, agentId: agentId), size: size)
    }

    private func buildIcon(for brand: KithClientBrand, size: CGFloat) -> NSImage {
        let fm = FileManager.default
        for appPath in brand.appBundleCandidates where fm.fileExists(atPath: appPath) {
            let appIcon = NSWorkspace.shared.icon(forFile: appPath)
            // macOS .app squircle icons carry ~9% transparent outer margin; slight overdraw
            // aligns their visual optical edge cleanly with text and vector icons.
            let pad = size * 0.08
            let resized = NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
                NSGraphicsContext.current?.imageInterpolation = .high
                let drawRect = rect.insetBy(dx: -pad, dy: -pad)
                appIcon.draw(in: drawRect, from: .zero, operation: .sourceOver, fraction: 1.0)
                return true
            }
            resized.isTemplate = false
            return resized
        }
        return drawVectorBrandMark(brand, size: size)
    }

    private func drawVectorBrandMark(_ brand: KithClientBrand, size: CGFloat) -> NSImage {
        let image = NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
            let inset = rect.insetBy(dx: 0.5, dy: 0.5)
            let r = inset.width * 0.23
            let bg = NSBezierPath(roundedRect: inset, xRadius: r, yRadius: r)

            switch brand {
            case .claude:
                NSColor(srgbRed: 0.85, green: 0.47, blue: 0.34, alpha: 1.0).setFill()
                bg.fill()
                NSColor.white.setStroke()
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.31
                let rays = NSBezierPath()
                rays.lineWidth = max(1.3, size * 0.095)
                rays.lineCapStyle = .round
                for i in 0..<8 {
                    let a = CGFloat(i) * (.pi / 4.0)
                    rays.move(to: NSPoint(x: cx + cos(a) * rad * 0.28, y: cy + sin(a) * rad * 0.28))
                    rays.line(to: NSPoint(x: cx + cos(a) * rad, y: cy + sin(a) * rad))
                }
                rays.stroke()

            case .gemini:
                let grad = NSGradient(colors: [
                    NSColor(srgbRed: 0.26, green: 0.52, blue: 0.96, alpha: 1.0),
                    NSColor(srgbRed: 0.61, green: 0.45, blue: 0.80, alpha: 1.0)
                ])
                grad?.draw(in: bg, angle: -45)
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.34
                let star = NSBezierPath()
                star.move(to: NSPoint(x: cx, y: cy + rad))
                star.curve(to: NSPoint(x: cx + rad, y: cy), controlPoint1: NSPoint(x: cx + rad * 0.14, y: cy + rad * 0.14), controlPoint2: NSPoint(x: cx + rad * 0.14, y: cy + rad * 0.14))
                star.curve(to: NSPoint(x: cx, y: cy - rad), controlPoint1: NSPoint(x: cx + rad * 0.14, y: cy - rad * 0.14), controlPoint2: NSPoint(x: cx + rad * 0.14, y: cy - rad * 0.14))
                star.curve(to: NSPoint(x: cx - rad, y: cy), controlPoint1: NSPoint(x: cx - rad * 0.14, y: cy - rad * 0.14), controlPoint2: NSPoint(x: cx - rad * 0.14, y: cy - rad * 0.14))
                star.curve(to: NSPoint(x: cx, y: cy + rad), controlPoint1: NSPoint(x: cx - rad * 0.14, y: cy + rad * 0.14), controlPoint2: NSPoint(x: cx - rad * 0.14, y: cy + rad * 0.14))
                star.close()
                NSColor.white.setFill()
                star.fill()

            case .cursor:
                NSColor(srgbRed: 0.12, green: 0.12, blue: 0.14, alpha: 1.0).setFill()
                bg.fill()
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.32
                let hex = NSBezierPath()
                for i in 0..<6 {
                    let a = CGFloat(i) * (.pi / 3.0) - (.pi / 6.0)
                    let p = NSPoint(x: cx + cos(a) * rad, y: cy + sin(a) * rad)
                    if i == 0 { hex.move(to: p) } else { hex.line(to: p) }
                }
                hex.close()
                NSColor.white.withAlphaComponent(0.92).setStroke()
                hex.lineWidth = max(1.1, size * 0.075)
                hex.stroke()
                let inner = NSBezierPath()
                inner.move(to: NSPoint(x: cx, y: cy))
                inner.line(to: NSPoint(x: cx, y: cy - rad))
                inner.move(to: NSPoint(x: cx, y: cy))
                inner.line(to: NSPoint(x: cx + cos(.pi / 6.0) * rad, y: cy + sin(.pi / 6.0) * rad))
                inner.move(to: NSPoint(x: cx, y: cy))
                inner.line(to: NSPoint(x: cx - cos(.pi / 6.0) * rad, y: cy + sin(.pi / 6.0) * rad))
                inner.lineWidth = max(1.0, size * 0.065)
                inner.stroke()

            case .antigravity:
                let grad = NSGradient(colors: [
                    NSColor(srgbRed: 0.17, green: 0.43, blue: 0.94, alpha: 1.0),
                    NSColor(srgbRed: 0.11, green: 0.67, blue: 0.61, alpha: 1.0)
                ])
                grad?.draw(in: bg, angle: -45)
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.30
                let delta = NSBezierPath()
                delta.move(to: NSPoint(x: cx, y: cy + rad))
                delta.line(to: NSPoint(x: cx + rad * 0.88, y: cy - rad * 0.72))
                delta.line(to: NSPoint(x: cx, y: cy - rad * 0.22))
                delta.line(to: NSPoint(x: cx - rad * 0.88, y: cy - rad * 0.72))
                delta.close()
                NSColor.white.setFill()
                delta.fill()

            case .codex:
                NSColor(srgbRed: 0.09, green: 0.09, blue: 0.11, alpha: 1.0).setFill()
                bg.fill()
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.22
                NSColor.white.setStroke()
                for i in 0..<6 {
                    let a = CGFloat(i) * (.pi / 3.0)
                    let px = cx + cos(a) * rad * 0.62
                    let py = cy + sin(a) * rad * 0.62
                    let petal = NSBezierPath(ovalIn: NSRect(x: px - rad * 0.65, y: py - rad * 0.65, width: rad * 1.3, height: rad * 1.3))
                    petal.lineWidth = max(1.0, size * 0.065)
                    petal.stroke()
                }

            case .devin:
                NSColor(srgbRed: 0.09, green: 0.57, blue: 0.56, alpha: 1.0).setFill()
                bg.fill()
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.28
                let ring = NSBezierPath(ovalIn: NSRect(x: cx - rad, y: cy - rad, width: rad * 2, height: rad * 2))
                ring.lineWidth = max(1.4, size * 0.10)
                NSColor.white.setStroke()
                ring.stroke()

            case .opencode:
                NSColor(srgbRed: 0.18, green: 0.19, blue: 0.22, alpha: 1.0).setFill()
                bg.fill()
                let cx = rect.midX, cy = rect.midY, w = inset.width * 0.24, h = inset.height * 0.22
                let brackets = NSBezierPath()
                brackets.move(to: NSPoint(x: cx - w * 0.4, y: cy + h))
                brackets.line(to: NSPoint(x: cx - w, y: cy))
                brackets.line(to: NSPoint(x: cx - w * 0.4, y: cy - h))
                brackets.move(to: NSPoint(x: cx + w * 0.4, y: cy + h))
                brackets.line(to: NSPoint(x: cx + w, y: cy))
                brackets.line(to: NSPoint(x: cx + w * 0.4, y: cy - h))
                brackets.lineWidth = max(1.3, size * 0.085)
                brackets.lineCapStyle = .round
                brackets.lineJoinStyle = .round
                NSColor.white.setStroke()
                brackets.stroke()

            case .vscode:
                NSColor(srgbRed: 0.0, green: 0.47, blue: 0.84, alpha: 1.0).setFill()
                bg.fill()
                if let sym = makeSymbolIcon("chevron.left.forwardslash.chevron.right", color: .white, size: size * 0.48) {
                    let sr = NSRect(x: (rect.width - sym.size.width) / 2, y: (rect.height - sym.size.height) / 2, width: sym.size.width, height: sym.size.height)
                    sym.draw(in: sr)
                }

            case .grok:
                NSColor(srgbRed: 0.10, green: 0.10, blue: 0.12, alpha: 1.0).setFill()
                bg.fill()
                let cx = rect.midX, cy = rect.midY, rad = inset.width * 0.27
                let slash = NSBezierPath()
                slash.move(to: NSPoint(x: cx - rad, y: cy - rad))
                slash.line(to: NSPoint(x: cx + rad, y: cy + rad))
                slash.lineWidth = max(1.6, size * 0.11)
                slash.lineCapStyle = .round
                NSColor.white.setStroke()
                slash.stroke()

            case .terminal, .finder, .generic:
                NSColor.labelColor.withAlphaComponent(0.10).setFill()
                bg.fill()
                let symName = brand == .finder ? "folder" : "terminal"
                if let sym = makeSymbolIcon(symName, color: .secondaryLabelColor, size: size * 0.50) {
                    let sr = NSRect(x: (rect.width - sym.size.width) / 2, y: (rect.height - sym.size.height) / 2, width: sym.size.width, height: sym.size.height)
                    sym.draw(in: sr)
                }
            }
            return true
        }
        image.isTemplate = false
        return image
    }
}
