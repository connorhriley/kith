import AppKit
import Foundation

// Official Kith folded-K mark from assets/brand/mark.svg (viewBox 0 0 100 100).
// Menu bar uses monochrome template mode; menu header renders brand emerald (#09624F and #22C55E).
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

func makeSymbolIcon(_ name: String, color: NSColor? = nil, size: CGFloat = 13.5, weight: NSFont.Weight = .medium) -> NSImage? {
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

/// Renders pure transparent-background floating brand glyphs (zero opaque Dock-icon boxes)
/// designed specifically for native macOS Liquid Glass menus.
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

    func icon(for brand: KithClientBrand, size: CGFloat = 16) -> NSImage {
        let key = "\(brand.rawValue):\(Int(size * 10))"
        if let cached = cache[key] { return cached }
        let img = buildTransparentIcon(for: brand, size: size)
        cache[key] = img
        return img
    }

    func icon(client: String?, agentId: String? = nil, size: CGFloat = 16) -> NSImage {
        return icon(for: KithClientBrand.resolve(client: client, agentId: agentId), size: size)
    }

    /// Loads an official transparent PNG asset (never an opaque .icns Dock tile) and optionally tints it.
    private func loadTransparentAsset(paths: [String], size: CGFloat, tint: NSColor?, template: Bool) -> NSImage? {
        let fm = FileManager.default
        for p in paths where fm.fileExists(atPath: p) {
            guard let src = NSImage(contentsOfFile: p) else { continue }
            let out = NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
                NSGraphicsContext.current?.imageInterpolation = .high
                let inset = rect.insetBy(dx: size * 0.04, dy: size * 0.04)
                src.draw(in: inset, from: .zero, operation: .sourceOver, fraction: 1.0)
                if let tint = tint {
                    tint.set()
                    rect.fill(using: .sourceAtop)
                }
                return true
            }
            out.isTemplate = template
            return out
        }
        return nil
    }

    private func buildTransparentIcon(for brand: KithClientBrand, size: CGFloat) -> NSImage {
        switch brand {
        case .claude:
            let terracotta = NSColor(srgbRed: 0.85, green: 0.467, blue: 0.341, alpha: 1.0)
            if let asset = loadTransparentAsset(
                paths: [
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate@3x.png",
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate@2x.png",
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate.png"
                ],
                size: size,
                tint: terracotta,
                template: false
            ) {
                return asset
            }
            return drawTransparentVector(brand, size: size)

        case .antigravity:
            if let asset = loadTransparentAsset(
                paths: [
                    "/Applications/Gemini.app/Contents/Resources/AntigravityLogo.bundle/Assets.xcassets/logo_antigravity_color.imageset/logo_antigravity_color_3x.png",
                    "/Applications/Gemini.app/Contents/Resources/AntigravityLogo.bundle/Assets.xcassets/logo_antigravity_color.imageset/logo_antigravity_color_2x.png"
                ],
                size: size,
                tint: nil,
                template: false
            ) {
                return asset
            }
            return drawTransparentVector(brand, size: size)

        case .codex:
            if let asset = loadTransparentAsset(
                paths: [
                    "/Applications/ChatGPT.app/Contents/Resources/chatgptTemplate@2x.png",
                    "/Applications/ChatGPT.app/Contents/Resources/chatgptTemplate.png"
                ],
                size: size,
                tint: nil,
                template: true
            ) {
                return asset
            }
            return drawTransparentVector(brand, size: size)

        case .terminal:
            return makeSymbolIcon("terminal", size: size * 0.82) ?? drawTransparentVector(.terminal, size: size)

        case .finder:
            return makeSymbolIcon("folder", size: size * 0.82) ?? drawTransparentVector(.finder, size: size)

        default:
            return drawTransparentVector(brand, size: size)
        }
    }

    /// Pure floating transparent-background vector brand glyphs with zero opaque container boxes.
    private func drawTransparentVector(_ brand: KithClientBrand, size: CGFloat) -> NSImage {
        // Must determine template flag BEFORE NSImage's lazy drawingHandler closure runs.
        let templateMode: Bool = {
            switch brand {
            case .cursor, .codex, .opencode, .grok, .terminal, .finder, .generic:
                return true
            case .claude, .gemini, .antigravity, .devin, .vscode:
                return false
            }
        }()
        let image = NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
            let cx = rect.midX
            let cy = rect.midY
            let r = min(rect.width, rect.height) * 0.44

            switch brand {
            case .claude:
                // Organic Claude terracotta starburst (no background box).
                NSColor(srgbRed: 0.85, green: 0.467, blue: 0.341, alpha: 1.0).setFill()
                NSColor(srgbRed: 0.85, green: 0.467, blue: 0.341, alpha: 1.0).setStroke()
                let core = NSBezierPath(ovalIn: NSRect(x: cx - r * 0.24, y: cy - r * 0.24, width: r * 0.48, height: r * 0.48))
                core.fill()
                let raySpecs: [(CGFloat, CGFloat, CGFloat)] = [
                    (0.08, 0.96, 0.14), (0.66, 0.86, 0.12), (1.22, 0.98, 0.15),
                    (1.76, 0.88, 0.12), (2.34, 0.96, 0.14), (2.94, 0.84, 0.12),
                    (3.52, 0.94, 0.13), (4.10, 0.86, 0.12), (4.68, 0.95, 0.14),
                    (5.26, 0.88, 0.13), (5.80, 0.92, 0.12)
                ]
                for (angle, len, widthRatio) in raySpecs {
                    let ray = NSBezierPath()
                    ray.lineWidth = max(1.1, r * widthRatio * 1.4)
                    ray.lineCapStyle = .round
                    ray.move(to: NSPoint(x: cx + cos(angle) * r * 0.16, y: cy + sin(angle) * r * 0.16))
                    ray.line(to: NSPoint(x: cx + cos(angle) * r * len, y: cy + sin(angle) * r * len))
                    ray.stroke()
                }

            case .gemini:
                // Floating 4-point concave Gemini sparkle star with signature blue-violet gradient.
                let star = NSBezierPath()
                star.move(to: NSPoint(x: cx, y: cy + r))
                star.curve(to: NSPoint(x: cx + r, y: cy), controlPoint1: NSPoint(x: cx + r * 0.12, y: cy + r * 0.12), controlPoint2: NSPoint(x: cx + r * 0.12, y: cy + r * 0.12))
                star.curve(to: NSPoint(x: cx, y: cy - r), controlPoint1: NSPoint(x: cx + r * 0.12, y: cy - r * 0.12), controlPoint2: NSPoint(x: cx + r * 0.12, y: cy - r * 0.12))
                star.curve(to: NSPoint(x: cx - r, y: cy), controlPoint1: NSPoint(x: cx - r * 0.12, y: cy - r * 0.12), controlPoint2: NSPoint(x: cx - r * 0.12, y: cy - r * 0.12))
                star.curve(to: NSPoint(x: cx, y: cy + r), controlPoint1: NSPoint(x: cx - r * 0.12, y: cy + r * 0.12), controlPoint2: NSPoint(x: cx - r * 0.12, y: cy + r * 0.12))
                star.close()
                let grad = NSGradient(colors: [
                    NSColor(srgbRed: 0.259, green: 0.522, blue: 0.957, alpha: 1.0),
                    NSColor(srgbRed: 0.608, green: 0.447, blue: 0.796, alpha: 1.0)
                ])
                grad?.draw(in: star, angle: -45)

            case .cursor:
                // Pure transparent faceted 3D isometric Cursor cube (template: crisp white in dark mode, black in light mode).
                let dx = r * 0.866
                let dy = r * 0.50
                let top = NSPoint(x: cx, y: cy + r)
                let topR = NSPoint(x: cx + dx, y: cy + dy)
                let botR = NSPoint(x: cx + dx, y: cy - dy)
                let bot = NSPoint(x: cx, y: cy - r)
                let botL = NSPoint(x: cx - dx, y: cy - dy)
                let topL = NSPoint(x: cx - dx, y: cy + dy)
                let center = NSPoint(x: cx, y: cy)

                let fTop = NSBezierPath()
                fTop.move(to: top); fTop.line(to: topR); fTop.line(to: center); fTop.line(to: topL); fTop.close()
                NSColor.black.withAlphaComponent(0.35).setFill()
                fTop.fill()

                let fRight = NSBezierPath()
                fRight.move(to: topR); fRight.line(to: botR); fRight.line(to: bot); fRight.line(to: center); fRight.close()
                NSColor.black.withAlphaComponent(0.68).setFill()
                fRight.fill()

                let fLeft = NSBezierPath()
                fLeft.move(to: topL); fLeft.line(to: center); fLeft.line(to: bot); fLeft.line(to: botL); fLeft.close()
                NSColor.black.withAlphaComponent(0.95).setFill()
                fLeft.fill()

                let outline = NSBezierPath()
                outline.move(to: top); outline.line(to: topR); outline.line(to: botR); outline.line(to: bot); outline.line(to: botL); outline.line(to: topL); outline.close()
                outline.lineWidth = max(0.9, size * 0.055)
                outline.lineJoinStyle = .round
                NSColor.black.setStroke()
                outline.stroke()

            case .antigravity:
                // Pure floating curved Antigravity arch with signature multi-color gradient.
                let arch = NSBezierPath()
                arch.move(to: NSPoint(x: cx - r * 0.88, y: cy - r * 0.82))
                arch.curve(to: NSPoint(x: cx, y: cy + r * 0.92), controlPoint1: NSPoint(x: cx - r * 0.42, y: cy - r * 0.15), controlPoint2: NSPoint(x: cx - r * 0.32, y: cy + r * 0.92))
                arch.curve(to: NSPoint(x: cx + r * 0.88, y: cy - r * 0.82), controlPoint1: NSPoint(x: cx + r * 0.32, y: cy + r * 0.92), controlPoint2: NSPoint(x: cx + r * 0.42, y: cy - r * 0.15))
                arch.curve(to: NSPoint(x: cx, y: cy - r * 0.06), controlPoint1: NSPoint(x: cx + r * 0.50, y: cy - r * 0.82), controlPoint2: NSPoint(x: cx + r * 0.34, y: cy - r * 0.06))
                arch.curve(to: NSPoint(x: cx - r * 0.88, y: cy - r * 0.82), controlPoint1: NSPoint(x: cx - r * 0.34, y: cy - r * 0.06), controlPoint2: NSPoint(x: cx - r * 0.50, y: cy - r * 0.82))
                arch.close()
                let grad = NSGradient(colors: [
                    NSColor(srgbRed: 0.19, green: 0.53, blue: 0.98, alpha: 1.0),
                    NSColor(srgbRed: 0.22, green: 0.72, blue: 0.44, alpha: 1.0),
                    NSColor(srgbRed: 0.98, green: 0.68, blue: 0.12, alpha: 1.0),
                    NSColor(srgbRed: 0.92, green: 0.29, blue: 0.23, alpha: 1.0)
                ])
                grad?.draw(in: arch, angle: 65)

            case .codex:
                // Pure floating OpenAI/Codex 6-petal rosette knot (template monochrome).
                NSColor.black.setStroke()
                let petalR = r * 0.44
                for i in 0..<6 {
                    let a = CGFloat(i) * (.pi / 3.0)
                    let px = cx + cos(a) * r * 0.46
                    let py = cy + sin(a) * r * 0.46
                    let petal = NSBezierPath(ovalIn: NSRect(x: px - petalR, y: py - petalR, width: petalR * 2, height: petalR * 2))
                    petal.lineWidth = max(1.15, size * 0.075)
                    petal.stroke()
                }

            case .devin:
                // Pure floating Devin interlocking 3-node teal emblem.
                let teal = NSColor(srgbRed: 0.09, green: 0.72, blue: 0.65, alpha: 1.0)
                teal.setStroke()
                teal.setFill()
                let nodeR = r * 0.30
                for i in 0..<3 {
                    let a = CGFloat(i) * (2.0 * .pi / 3.0) + (.pi / 2.0)
                    let px = cx + cos(a) * r * 0.52
                    let py = cy + sin(a) * r * 0.52
                    let dot = NSBezierPath(ovalIn: NSRect(x: px - nodeR, y: py - nodeR, width: nodeR * 2, height: nodeR * 2))
                    dot.fill()
                }
                let link = NSBezierPath(ovalIn: NSRect(x: cx - r * 0.50, y: cy - r * 0.50, width: r, height: r))
                link.lineWidth = max(1.2, size * 0.085)
                link.stroke()

            case .vscode:
                // Pure floating VS Code ribbon mark.
                let blue = NSColor(srgbRed: 0.0, green: 0.52, blue: 0.90, alpha: 1.0)
                blue.setStroke()
                let ribbon = NSBezierPath()
                ribbon.move(to: NSPoint(x: cx - r * 0.78, y: cy - r * 0.46))
                ribbon.line(to: NSPoint(x: cx + r * 0.68, y: cy + r * 0.78))
                ribbon.line(to: NSPoint(x: cx + r * 0.68, y: cy - r * 0.78))
                ribbon.line(to: NSPoint(x: cx - r * 0.78, y: cy + r * 0.46))
                ribbon.lineWidth = max(1.6, size * 0.12)
                ribbon.lineCapStyle = .round
                ribbon.lineJoinStyle = .round
                ribbon.stroke()

            case .opencode:
                NSColor.black.setStroke()
                let w = r * 0.75, h = r * 0.62
                let b = NSBezierPath()
                b.move(to: NSPoint(x: cx - w * 0.32, y: cy + h))
                b.line(to: NSPoint(x: cx - w, y: cy))
                b.line(to: NSPoint(x: cx - w * 0.32, y: cy - h))
                b.move(to: NSPoint(x: cx + w * 0.32, y: cy + h))
                b.line(to: NSPoint(x: cx + w, y: cy))
                b.line(to: NSPoint(x: cx + w * 0.32, y: cy - h))
                b.lineWidth = max(1.3, size * 0.095)
                b.lineCapStyle = .round
                b.lineJoinStyle = .round
                b.stroke()

            case .grok:
                NSColor.black.setStroke()
                let ring = NSBezierPath(ovalIn: NSRect(x: cx - r * 0.78, y: cy - r * 0.78, width: r * 1.56, height: r * 1.56))
                ring.lineWidth = max(1.2, size * 0.085)
                ring.stroke()
                let slash = NSBezierPath()
                slash.move(to: NSPoint(x: cx - r * 0.56, y: cy - r * 0.56))
                slash.line(to: NSPoint(x: cx + r * 0.76, y: cy + r * 0.76))
                slash.lineWidth = max(1.4, size * 0.095)
                slash.lineCapStyle = .round
                slash.stroke()

            case .terminal, .finder, .generic:
                let symName = brand == .finder ? "folder" : "terminal"
                if let sym = makeSymbolIcon(symName, size: size * 0.78) {
                    let sr = NSRect(x: (rect.width - sym.size.width) / 2, y: (rect.height - sym.size.height) / 2, width: sym.size.width, height: sym.size.height)
                    sym.draw(in: sr)
                }
            }
            return true
        }
        image.isTemplate = templateMode
        return image
    }
}
