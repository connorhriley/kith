import AppKit

/// What VoiceOver says about the menu bar icon.
func spokenStatus(count: Int, warning: Bool, tooltip: String) -> String {
    let detail = tooltip.hasPrefix("Kith: ") ? String(tooltip.dropFirst(6)) : tooltip
    if !detail.isEmpty { return detail }
    if warning { return "needs attention" }
    return count > 0 ? "\(count) active" : "watching"
}

/// Asks before something that can't be undone. Return does nothing here, so a stray key press can't confirm it.
/// Escape cancels.
func destructiveAlert(title: String, message: String, confirmLabel: String) -> NSAlert {
    let alert = NSAlert()
    alert.messageText = title
    alert.informativeText = message
    alert.alertStyle = .warning
    let confirm = alert.addButton(withTitle: confirmLabel)
    confirm.keyEquivalent = ""
    confirm.hasDestructiveAction = true
    let cancel = alert.addButton(withTitle: "Cancel")
    cancel.keyEquivalent = "\u{1b}"
    alert.window.initialFirstResponder = cancel
    return alert
}

/// A text box in a form: Tab and Shift-Tab move between controls instead of typing a tab.
final class FormTextView: NSTextView {
    /// Where Tab goes when macOS only lets it reach text fields, which is the default.
    weak var fallback: NSView?

    override func insertTab(_ sender: Any?) { leave(to: nextValidKeyView) }
    override func insertBacktab(_ sender: Any?) { leave(to: previousValidKeyView) }

    private func leave(to view: NSView?) {
        guard let target = view.flatMap({ $0 === self ? nil : $0 }) ?? fallback else { return }
        window?.makeFirstResponder(target)
    }
}

/// Puts a form with one text box into an alert, ready to type in and to leave with Tab.
func attachForm(_ form: NSView, typing text: FormTextView, to alert: NSAlert) {
    alert.accessoryView = form
    alert.layout()
    alert.window.recalculateKeyViewLoop()
    text.fallback = alert.buttons.first
    alert.window.initialFirstResponder = text
}
