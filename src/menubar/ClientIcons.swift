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

func makeSymbolIcon(_ name: String, color: NSColor? = nil, size: CGFloat = 13.0, weight: NSFont.Weight = .regular) -> NSImage? {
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

/// Renders optically uniform (~13.5pt visual bounds on a 16pt canvas), pure transparent
/// monochrome Liquid Glass template marks so every client logo aligns seamlessly with native SF Symbols.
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
        let img = buildUniformTemplateIcon(for: brand, size: size)
        cache[key] = img
        return img
    }

    func icon(client: String?, agentId: String? = nil, size: CGFloat = 16) -> NSImage {
        return icon(for: KithClientBrand.resolve(client: client, agentId: agentId), size: size)
    }

    /// Trims built-in transparent padding from a PNG asset and scales its actual ink bounds
    /// to a uniform optical target size inside a square template canvas.
    private func loadCroppedTemplateAsset(paths: [String], canvasSize: CGFloat, opticalSize: CGFloat) -> NSImage? {
        let fm = FileManager.default
        for p in paths where fm.fileExists(atPath: p) {
            guard let src = NSImage(contentsOfFile: p),
                  let cg = src.cgImage(forProposedRect: nil, context: nil, hints: nil) else { continue }
            let cropped = trimAlphaBounds(cg) ?? cg
            let w = CGFloat(cropped.width)
            let h = CGFloat(cropped.height)
            guard w > 0 && h > 0 else { continue }
            let scale = opticalSize / max(w, h)
            let drawW = w * scale
            let drawH = h * scale
            let drawRect = NSRect(
                x: (canvasSize - drawW) / 2.0,
                y: (canvasSize - drawH) / 2.0,
                width: drawW,
                height: drawH
            )
            let croppedNS = NSImage(cgImage: cropped, size: NSSize(width: w, height: h))
            let out = NSImage(size: NSSize(width: canvasSize, height: canvasSize), flipped: false) { rect in
                NSGraphicsContext.current?.imageInterpolation = .high
                croppedNS.draw(in: drawRect, from: .zero, operation: .sourceOver, fraction: 1.0)
                NSColor.black.set()
                rect.fill(using: .sourceAtop)
                return true
            }
            out.isTemplate = true
            return out
        }
        return nil
    }

    private func trimAlphaBounds(_ cg: CGImage) -> CGImage? {
        let width = cg.width
        let height = cg.height
        guard width > 0, height > 0 else { return nil }
        var bytes = [UInt8](repeating: 0, count: width * height * 4)
        guard let ctx = CGContext(
            data: &bytes,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else { return nil }
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: width, height: height))

        var minX = width, minY = height, maxX = -1, maxY = -1
        for y in 0..<height {
            let rowOffset = y * width * 4
            for x in 0..<width {
                if bytes[rowOffset + x * 4 + 3] > 18 {
                    if x < minX { minX = x }
                    if x > maxX { maxX = x }
                    if y < minY { minY = y }
                    if y > maxY { maxY = y }
                }
            }
        }
        guard maxX >= minX, maxY >= minY else { return nil }
        return cg.cropping(to: CGRect(x: minX, y: minY, width: maxX - minX + 1, height: maxY - minY + 1))
    }

    private func buildUniformTemplateIcon(for brand: KithClientBrand, size: CGFloat) -> NSImage {
        let optical = size * 0.84 // ~13.4pt visual bounds inside 16pt canvas

        switch brand {
        case .claude:
            if let asset = loadCroppedTemplateAsset(
                paths: [
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate@3x.png",
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate@2x.png",
                    "/Applications/Claude.app/Contents/Resources/TrayIconTemplate.png"
                ],
                canvasSize: size,
                opticalSize: optical
            ) {
                return asset
            }
            return drawUniformVector(brand, size: size, opticalSize: optical)

        case .antigravity:
            if let asset = loadCroppedTemplateAsset(
                paths: [
                    "/Applications/Gemini.app/Contents/Resources/AntigravityLogo.bundle/Assets.xcassets/logo_antigravity_color.imageset/logo_antigravity_color_3x.png",
                    "/Applications/Gemini.app/Contents/Resources/AntigravityLogo.bundle/Assets.xcassets/logo_antigravity_color.imageset/logo_antigravity_color_2x.png"
                ],
                canvasSize: size,
                opticalSize: optical
            ) {
                return asset
            }
            return drawUniformVector(brand, size: size, opticalSize: optical)

        case .codex:
            if let asset = loadCroppedTemplateAsset(
                paths: [
                    "/Applications/ChatGPT.app/Contents/Resources/chatgptTemplate@2x.png",
                    "/Applications/ChatGPT.app/Contents/Resources/chatgptTemplate.png"
                ],
                canvasSize: size,
                opticalSize: optical
            ) {
                return asset
            }
            return drawUniformVector(brand, size: size, opticalSize: optical)

        case .terminal:
            return makeSymbolIcon("terminal", size: 13.0, weight: .regular) ?? drawUniformVector(.terminal, size: size, opticalSize: optical)

        case .finder:
            return makeSymbolIcon("folder", size: 13.0, weight: .regular) ?? drawUniformVector(.finder, size: size, opticalSize: optical)

        default:
            return drawUniformVector(brand, size: size, opticalSize: optical)
        }
    }

    /// Pure floating transparent monochrome template vector glyphs with uniform optical size.
    private func drawUniformVector(_ brand: KithClientBrand, size: CGFloat, opticalSize: CGFloat) -> NSImage {
        let image = NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
            let cx = rect.midX
            let cy = rect.midY
            let r = opticalSize * 0.50

            NSColor.black.setFill()
            NSColor.black.setStroke()

            switch brand {
            case .claude:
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
                let star = NSBezierPath()
                star.move(to: NSPoint(x: cx, y: cy + r))
                star.curve(to: NSPoint(x: cx + r, y: cy), controlPoint1: NSPoint(x: cx + r * 0.12, y: cy + r * 0.12), controlPoint2: NSPoint(x: cx + r * 0.12, y: cy + r * 0.12))
                star.curve(to: NSPoint(x: cx, y: cy - r), controlPoint1: NSPoint(x: cx + r * 0.12, y: cy - r * 0.12), controlPoint2: NSPoint(x: cx + r * 0.12, y: cy - r * 0.12))
                star.curve(to: NSPoint(x: cx - r, y: cy), controlPoint1: NSPoint(x: cx - r * 0.12, y: cy - r * 0.12), controlPoint2: NSPoint(x: cx - r * 0.12, y: cy - r * 0.12))
                star.curve(to: NSPoint(x: cx, y: cy + r), controlPoint1: NSPoint(x: cx - r * 0.12, y: cy + r * 0.12), controlPoint2: NSPoint(x: cx - r * 0.12, y: cy + r * 0.12))
                star.close()
                star.fill()

            case .cursor:
                // Light, crisp isometric cube matching regular SF Symbol optical weight.
                let dx = r * 0.866
                let dy = r * 0.50
                let top = NSPoint(x: cx, y: cy + r)
                let topR = NSPoint(x: cx + dx, y: cy + dy)
                let botR = NSPoint(x: cx + dx, y: cy - dy)
                let bot = NSPoint(x: cx, y: cy - r)
                let botL = NSPoint(x: cx - dx, y: cy - dy)
                let topL = NSPoint(x: cx - dx, y: cy + dy)
                let center = NSPoint(x: cx, y: cy)

                // Subtle single-plane fill for 3D legibility without looking chunky.
                let fRight = NSBezierPath()
                fRight.move(to: topR); fRight.line(to: botR); fRight.line(to: bot); fRight.line(to: center); fRight.close()
                NSColor.black.withAlphaComponent(0.32).setFill()
                fRight.fill()

                let wire = NSBezierPath()
                wire.move(to: top); wire.line(to: topR); wire.line(to: botR); wire.line(to: bot); wire.line(to: botL); wire.line(to: topL); wire.close()
                wire.move(to: topL); wire.line(to: center); wire.line(to: topR)
                wire.move(to: center); wire.line(to: bot)
                wire.lineWidth = 1.15
                wire.lineJoinStyle = .round
                wire.lineCapStyle = .round
                NSColor.black.setStroke()
                wire.stroke()

            case .antigravity:
                let arch = NSBezierPath()
                arch.move(to: NSPoint(x: cx - r * 0.88, y: cy - r * 0.82))
                arch.curve(to: NSPoint(x: cx, y: cy + r * 0.92), controlPoint1: NSPoint(x: cx - r * 0.42, y: cy - r * 0.15), controlPoint2: NSPoint(x: cx - r * 0.32, y: cy + r * 0.92))
                arch.curve(to: NSPoint(x: cx + r * 0.88, y: cy - r * 0.82), controlPoint1: NSPoint(x: cx + r * 0.32, y: cy + r * 0.92), controlPoint2: NSPoint(x: cx + r * 0.42, y: cy - r * 0.15))
                arch.curve(to: NSPoint(x: cx, y: cy - r * 0.06), controlPoint1: NSPoint(x: cx + r * 0.50, y: cy - r * 0.82), controlPoint2: NSPoint(x: cx + r * 0.34, y: cy - r * 0.06))
                arch.curve(to: NSPoint(x: cx - r * 0.88, y: cy - r * 0.82), controlPoint1: NSPoint(x: cx - r * 0.34, y: cy - r * 0.06), controlPoint2: NSPoint(x: cx - r * 0.50, y: cy - r * 0.82))
                arch.close()
                arch.fill()

            case .codex:
                let petalR = r * 0.44
                for i in 0..<6 {
                    let a = CGFloat(i) * (.pi / 3.0)
                    let px = cx + cos(a) * r * 0.46
                    let py = cy + sin(a) * r * 0.46
                    let petal = NSBezierPath(ovalIn: NSRect(x: px - petalR, y: py - petalR, width: petalR * 2, height: petalR * 2))
                    petal.lineWidth = 1.15
                    petal.stroke()
                }

            case .devin:
                let nodeR = r * 0.28
                for i in 0..<3 {
                    let a = CGFloat(i) * (2.0 * .pi / 3.0) + (.pi / 2.0)
                    let px = cx + cos(a) * r * 0.54
                    let py = cy + sin(a) * r * 0.54
                    let dot = NSBezierPath(ovalIn: NSRect(x: px - nodeR, y: py - nodeR, width: nodeR * 2, height: nodeR * 2))
                    dot.fill()
                }
                let link = NSBezierPath(ovalIn: NSRect(x: cx - r * 0.52, y: cy - r * 0.52, width: r * 1.04, height: r * 1.04))
                link.lineWidth = 1.15
                link.stroke()

            case .vscode:
                let ribbon = NSBezierPath()
                ribbon.move(to: NSPoint(x: cx - r * 0.78, y: cy - r * 0.46))
                ribbon.line(to: NSPoint(x: cx + r * 0.68, y: cy + r * 0.78))
                ribbon.line(to: NSPoint(x: cx + r * 0.68, y: cy - r * 0.78))
                ribbon.line(to: NSPoint(x: cx - r * 0.78, y: cy + r * 0.46))
                ribbon.lineWidth = 1.4
                ribbon.lineCapStyle = .round
                ribbon.lineJoinStyle = .round
                ribbon.stroke()

            case .opencode:
                let w = r * 0.75, h = r * 0.62
                let b = NSBezierPath()
                b.move(to: NSPoint(x: cx - w * 0.32, y: cy + h))
                b.line(to: NSPoint(x: cx - w, y: cy))
                b.line(to: NSPoint(x: cx - w * 0.32, y: cy - h))
                b.move(to: NSPoint(x: cx + w * 0.32, y: cy + h))
                b.line(to: NSPoint(x: cx + w, y: cy))
                b.line(to: NSPoint(x: cx + w * 0.32, y: cy - h))
                b.lineWidth = 1.2
                b.lineCapStyle = .round
                b.lineJoinStyle = .round
                b.stroke()

            case .grok:
                let ring = NSBezierPath(ovalIn: NSRect(x: cx - r * 0.78, y: cy - r * 0.78, width: r * 1.56, height: r * 1.56))
                ring.lineWidth = 1.15
                ring.stroke()
                let slash = NSBezierPath()
                slash.move(to: NSPoint(x: cx - r * 0.56, y: cy - r * 0.56))
                slash.line(to: NSPoint(x: cx + r * 0.76, y: cy + r * 0.76))
                slash.lineWidth = 1.3
                slash.lineCapStyle = .round
                slash.stroke()

            case .terminal, .finder, .generic:
                let symName = brand == .finder ? "folder" : "terminal"
                if let sym = makeSymbolIcon(symName, size: 13.0, weight: .regular) {
                    let sr = NSRect(x: (rect.width - sym.size.width) / 2, y: (rect.height - sym.size.height) / 2, width: sym.size.width, height: sym.size.height)
                    sym.draw(in: sr)
                }
            }
            return true
        }
        image.isTemplate = true
        return image
    }
}
