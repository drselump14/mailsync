// mailsync widget: the Inbox on the desktop of every display, under every
// window: the overview the local model made, then the mail grouped by the
// step suggested, one line each (its summary on hover). Click a mail to
// open it in the mail TUI; hover for the step, Open and more. Drag it anywhere
// but a mail; each display's stays where left.
//
// It reads `mailsync inbox --json` (cache only, no model asked) every
// 20 s and after each action. Settings (defaults write
// local.mailsync.widget KEY VALUE):
//   config   mailsync config file (default: mailsync's own)
//   limit    mails shown (default 10), grouped by the step suggested
//            (todo, read, unsubscribe, spam, archive, none), newest
//            first in each: the more pressing groups get the room
//   mailsync path of the mailsync binary (default: found in PATH dirs)
//   theme    classic (default) or graphite: see Theme
//   opacity  the panel's, 0 to 1 (default 0.5; cliptui's is 0.8)
import AppKit
import SwiftUI

// MARK: data

struct Mail: Decodable, Identifiable, Equatable {
    let id: String
    let subject: String
    let from: String
    let unread: Bool
    let summary: String?
    let action: String?
    let date_relative: String?
}

struct Inbox: Decodable {
    let count: Int
    let unread: Int
    let overview: String?
    let messages: [Mail]
}

enum Settings {
    static let d = UserDefaults.standard // the app's own domain: local.mailsync.widget
    static var config: String? { d.string(forKey: "config").map { NSString(string: $0).expandingTildeInPath } }
    static var limit: Int { let n = d.integer(forKey: "limit"); return n > 0 ? n : 10 }
    static var opacity: CGFloat? { d.object(forKey: "opacity") == nil ? nil : CGFloat(d.double(forKey: "opacity")) }
    static var mailsync: String {
        if let p = d.string(forKey: "mailsync") { return p }
        let home = NSHomeDirectory()
        for p in ["/usr/local/bin/mailsync", "/opt/homebrew/bin/mailsync", home + "/.local/bin/mailsync", home + "/go/bin/mailsync"]
        where FileManager.default.isExecutableFile(atPath: p) {
            return p
        }
        return "/usr/local/bin/mailsync"
    }
    // A GUI app's PATH is bare: kitty and friends live here.
    static let path = ["/opt/homebrew/bin", "/opt/homebrew/sbin", NSHomeDirectory() + "/.nix-profile/bin",
                       NSHomeDirectory() + "/.local/bin", "/usr/local/bin", "/usr/bin", "/bin"].joined(separator: ":")
}

// run runs mailsync with args (the config first, when set) and gives its
// output, off the main thread.
func run(_ args: [String]) async -> (Data, Bool) {
    let (out, _, ok) = await runFull(args)
    return (out, ok)
}

// runFull is run with what mailsync said on stderr too (why it failed).
func runFull(_ args: [String]) async -> (Data, String, Bool) {
    await withCheckedContinuation { cont in
        DispatchQueue.global().async {
            let p = Process()
            p.executableURL = URL(fileURLWithPath: Settings.mailsync)
            var a: [String] = []
            if let c = Settings.config { a += ["-c", c] }
            p.arguments = a + args
            var env = ProcessInfo.processInfo.environment
            env["PATH"] = Settings.path
            p.environment = env
            let out = Pipe(), errp = Pipe()
            p.standardOutput = out
            p.standardError = errp
            do {
                try p.run()
                let data = out.fileHandleForReading.readDataToEndOfFile()
                let e = errp.fileHandleForReading.readDataToEndOfFile()
                p.waitUntilExit()
                cont.resume(returning: (data, String(decoding: e, as: UTF8.self), p.terminationStatus == 0))
            } catch {
                cont.resume(returning: (Data(), error.localizedDescription, false))
            }
        }
    }
}

@MainActor
final class Model: ObservableObject {
    @Published var inbox: Inbox?
    @Published var error: String?
    @Published var busy: Set<String> = []
    private var timer: Timer?

    func start() {
        refresh()
        timer = Timer.scheduledTimer(withTimeInterval: 20, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.refresh() }
        }
    }

    func refresh() {
        Task {
            let (data, ok) = await run(["inbox", "--json"]) // all: grouped, then cut to limit
            guard ok, let ib = try? JSONDecoder().decode(Inbox.self, from: data) else {
                error = "mailsync inbox failed (\(Settings.mailsync))"
                return
            }
            error = nil
            inbox = ib
        }
    }

    // act takes a step on the mail with mailsync act (as mailsync tui
    // would: Todoist, sync, history); unsubscribe and spam ask first.
    func act(_ step: String, _ m: Mail) {
        let real = step == "accept" ? (m.action ?? "") : step
        if real == "unsubscribe" || real == "spam" {
            NSApp.activate(ignoringOtherApps: true)
            let a = NSAlert()
            a.messageText = real == "spam" ? "Move to spam?" : "Unsubscribe from \(m.from)?"
            a.informativeText = real == "spam"
                ? "\(m.from): \(m.subject)\nMoved to the spam folder on the server."
                : "\(m.subject)\nThe mail is archived once done."
            a.addButton(withTitle: real == "spam" ? "Spam" : "Unsubscribe")
            a.addButton(withTitle: "Cancel")
            if a.runModal() != .alertFirstButtonReturn { return }
        }
        busy.insert(m.id)
        Task {
            let (_, why, ok) = await runFull(["act", step, m.id])
            busy.remove(m.id)
            error = ok ? nil : "\(step): " + why.trimmingCharacters(in: .whitespacesAndNewlines).replacingOccurrences(of: "error: ", with: "")
            refresh()
        }
    }

    // open shows the mail in the mail TUI, in its own kitty window (Terminal
    // without kitty).
    func open(_ m: Mail) {
        let kitty = "/Applications/kitty.app/Contents/MacOS/kitty"
        var cmd = "exec \(sh(Settings.mailsync))"
        if let c = Settings.config { cmd += " -c \(sh(c))" }
        cmd += " open \(sh(m.id))"
        let p = Process()
        var env = ProcessInfo.processInfo.environment
        env["PATH"] = Settings.path
        env["EDITOR"] = env["EDITOR"] ?? "nvim"
        p.environment = env
        if FileManager.default.isExecutableFile(atPath: kitty) {
            p.executableURL = URL(fileURLWithPath: kitty)
            p.arguments = ["--title=mail", "sh", "-c", cmd]
        } else {
            let script = "tell application \"Terminal\" to do script \(appleScript("export PATH=\(sh(Settings.path)); " + cmd))\ntell application \"Terminal\" to activate"
            p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
            p.arguments = ["-e", script]
        }
        try? p.run()
    }
}

func sh(_ s: String) -> String { "'" + s.replacingOccurrences(of: "'", with: "'\\''") + "'" }
func appleScript(_ s: String) -> String {
    "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
}

// overviewText is the overview's lines as one paragraph ("Needs you:" kept
// with what follows), list bullets dropped.
func overviewText(_ t: String?) -> String {
    var out = ""
    for line in (t ?? "").split(separator: "\n") {
        var p = line.trimmingCharacters(in: .whitespaces)
        while let f = p.first, "-•*".contains(f) { p = String(p.dropFirst()).trimmingCharacters(in: .whitespaces) }
        if p.isEmpty { continue }
        out = out.isEmpty || out.hasSuffix(":") ? (out + " " + p).trimmingCharacters(in: .whitespaces) : out + " · " + p
    }
    return out
}

// MARK: view

// Theme is the widget's look, chosen with `defaults write
// local.mailsync.widget theme NAME`:
//   classic   the Übersicht widget it replaces: monospace, a red
//             count, yellow subjects, grey senders (the default)
//   graphite  the system font, white subjects
// Both on a translucent, blurred panel like the cliptui popup (kitty's
// background_opacity 0.8 and background_blur 8).
struct Theme {
    let monospaced: Bool
    let blur: Int // the blur radius of what is behind (0: none)
    let tint: CGFloat // the panel's opacity (#393939, kitty's background)
    let count, icon, dot, label, sec, ter, overview, from, subject: Color
    func font(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font {
        .system(size: size, weight: weight, design: monospaced ? .monospaced : .default)
    }
    static let classic = Theme(monospaced: true, blur: 8, tint: 0.5,
        count: hex(0xef4444), icon: hex(0xef4444), dot: hex(0xef4444), label: .white, sec: hex(0x9ca3af),
        ter: hex(0x9ca3af), overview: hex(0xd4d4d4), from: hex(0x9ca3af), subject: hex(0xfacc15))
    static let graphite = Theme(monospaced: false, blur: 8, tint: 0.5,
        count: hex(0xf4f4f5), icon: hex(0xfb923c), dot: hex(0xfacc15), label: hex(0xa1a1aa), sec: hex(0xa1a1aa),
        ter: hex(0x8b8b93), overview: hex(0xe4e4e7), from: hex(0xa1a1aa), subject: hex(0xf4f4f5))
}

func hex(_ v: UInt32) -> Color {
    Color(red: Double(v >> 16 & 0xff) / 255, green: Double(v >> 8 & 0xff) / 255, blue: Double(v & 0xff) / 255)
}

var theme: Theme { Settings.d.string(forKey: "theme") == "graphite" ? .graphite : .classic }

func mono(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { theme.font(size, weight) }

let steps: [String: (String, Color)] = [
    "todo": ("TODO", Color(red: 0.98, green: 0.57, blue: 0.24)),
    "open": ("READ", Color(red: 0.22, green: 0.74, blue: 0.97)),
    "unsubscribe": ("UNSUB", Color(red: 0.65, green: 0.55, blue: 0.98)),
    "spam": ("SPAM", Color(red: 0.97, green: 0.44, blue: 0.44)),
    "archive": ("ARCH", Color(red: 0.29, green: 0.87, blue: 0.50)),
]


// groupOrder is the order the groups are listed in: what needs you first.
let groupOrder = ["todo", "open", "unsubscribe", "spam", "archive", ""]

struct Group { let key: String; let mails: [Mail]; let total: Int }

// groups sorts the mail into its step's group (in the order mailsync gives
// it: newest first), then keeps the first limit mails, groups in order.
func groups(_ ms: [Mail], limit: Int) -> [Group] {
    var room = limit
    var out: [Group] = []
    for k in groupOrder {
        let all = ms.filter { groupOrder.contains($0.action ?? "") ? ($0.action ?? "") == k : k == "" }
        let shown = Array(all.prefix(max(0, room)))
        room -= shown.count
        if !shown.isEmpty { out.append(Group(key: k, mails: shown, total: all.count)) }
    }
    return out
}

struct GroupHead: View {
    let key: String
    let shown: Int
    let total: Int
    var body: some View {
        let (name, color) = steps[key] ?? ("NO SUGGESTION", Color.gray)
        HStack(spacing: 6) {
            Text(groupName[key] ?? name).font(mono(10, .bold)).foregroundStyle(color)
            Text(shown < total ? "\(shown) of \(total)" : "\(total)").font(mono(10)).foregroundStyle(theme.ter)
            Rectangle().fill(color.opacity(0.35)).frame(height: 1)
        }
        .padding(.top, 4).padding(.horizontal, 8)
    }
}

let groupName = ["todo": "TODO", "open": "READ", "unsubscribe": "UNSUBSCRIBE", "spam": "SPAM", "archive": "ARCHIVE"]

struct MailRow: View {
    let mail: Mail
    @ObservedObject var model: Model
    @State private var hover = false

    var body: some View {
        VStack(alignment: .leading, spacing: 1) {
            HStack(spacing: 6) { // from and subject on one line; the step is the group's title
                if mail.unread {
                    Circle().fill(theme.dot).frame(width: 5, height: 5)
                }
                Text(mail.from).font(mono(11, .semibold)).foregroundStyle(theme.from).lineLimit(1)
                    .frame(maxWidth: 120, alignment: .leading).fixedSize(horizontal: true, vertical: false)
                Text(mail.subject.isEmpty ? "(no subject)" : mail.subject)
                    .font(mono(12, mail.unread ? .semibold : .regular)).foregroundStyle(theme.subject)
                    .lineLimit(1).truncationMode(.tail)
                    .layoutPriority(-1)
                Spacer(minLength: 4)
                if model.busy.contains(mail.id) {
                    ProgressView().controlSize(.small)
                } else if hover {
                    if let a = mail.action, let (name, color) = steps[a] {
                        Button("✓ " + (acceptLabel[a] ?? name.capitalized)) { model.act("accept", mail) }
                            .buttonStyle(Chip(tint: color))
                            .help("Accept the suggestion: \(stepVerb[a] ?? a)")
                    }
                    Button("Open") { model.open(mail) }.buttonStyle(Chip())
                    Menu {
                        Button("Archive") { model.act("archive", mail) }
                        Button("Todo") { model.act("todo", mail) }
                        Button(mail.unread ? "Mark read" : "Mark unread") { model.act("read", mail) }
                        Divider()
                        Button("Unsubscribe…") { model.act("unsubscribe", mail) }
                        Button("Spam…") { model.act("spam", mail) }
                    } label: { Text("⋯") }
                        .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize()
                        .buttonStyle(Chip())
                } else if let d = mail.date_relative {
                    Text(shortAge(d)).font(mono(10)).foregroundStyle(theme.ter)
                }
            }
        }
        .padding(.vertical, 4).padding(.horizontal, 8)
        .background(RoundedRectangle(cornerRadius: 8).fill(Color.white.opacity(hover ? 0.10 : 0)))
        .contentShape(Rectangle())
        .background(HoverArea(hover: $hover))
        .onTapGesture { model.open(mail) }
        .help(mail.summary ?? "") // the mail's own summary: on hover only
    }
}

// shortAge is "3 days ago" as "3d" (hours h, minutes m).
func shortAge(_ d: String) -> String {
    let parts = d.split(separator: " ")
    guard parts.count >= 2, let n = Int(parts[0]) else { return d }
    let unit = parts[1].hasPrefix("day") ? "d" : parts[1].hasPrefix("hour") ? "h" : parts[1].hasPrefix("min") ? "m"
        : parts[1].hasPrefix("week") ? "w" : parts[1].hasPrefix("month") ? "mo" : parts[1].hasPrefix("year") ? "y" : String(parts[1])
    return "\(n)\(unit)"
}

struct Chip: ButtonStyle {
    var tint: Color = .white
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(mono(10, .semibold))
            .foregroundStyle(tint == .white ? Color.white : tint)
            .padding(.horizontal, 7).padding(.vertical, 2)
            .background(Capsule().fill((tint == .white ? Color.white : tint).opacity(configuration.isPressed ? 0.45 : 0.22)))
    }
}

// acceptLabel is the accept button's word for each step.
let acceptLabel = ["todo": "Todo", "open": "Read", "unsubscribe": "Unsubscribe", "spam": "Spam", "archive": "Archive"]

// stepVerb says what accepting a step does.
let stepVerb = ["todo": "flag it as a todo", "open": "mark it read", "unsubscribe": "unsubscribe, then archive",
                "spam": "move it to spam", "archive": "archive it"]

struct WidgetView: View {
    @ObservedObject var model: Model

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Image(systemName: "envelope.fill").foregroundStyle(theme.icon)
                if let ib = model.inbox {
                    Text("\(ib.unread)").font(mono(19, .bold)).foregroundStyle(theme.count)
                    Text("unread").foregroundStyle(theme.label)
                    Text("· \(ib.count) in Inbox").foregroundStyle(theme.ter)
                } else {
                    Text("mailsync").font(mono(14, .semibold))
                }
                Spacer()
                Button { model.refresh() } label: { Image(systemName: "arrow.clockwise") }
                    .buttonStyle(.plain).foregroundStyle(.tertiary).focusable(false)
            }
            .font(mono(12))
            if let e = model.error {
                Text(e).font(mono(11)).foregroundStyle(hex(0xef4444))
            }
            if let ib = model.inbox {
                let ov = overviewText(ib.overview)
                if !ov.isEmpty {
                    Text(ov).font(mono(12)).foregroundStyle(theme.overview).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                        .padding(.vertical, 4)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                if ib.messages.isEmpty {
                    Text("Inbox zero 🎉").font(mono(12)).foregroundStyle(theme.ter).padding(.vertical, 8)
                }
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(groups(ib.messages, limit: Settings.limit), id: \.key) { g in
                        GroupHead(key: g.key, shown: g.mails.count, total: g.total)
                        ForEach(g.mails) { MailRow(mail: $0, model: model) }
                    }
                    let more = ib.messages.count - min(ib.messages.count, Settings.limit)
                    if more > 0 {
                        Text("+\(more) more in the Inbox").font(mono(10)).foregroundStyle(theme.ter).padding(.leading, 8)
                    }
                }
            }
        }
        .padding(.horizontal, 14).padding(.vertical, 20)
        .frame(width: 360, alignment: .topLeading) // a medium macOS desktop widget (Weather) is 360
        .shadow(color: .black.opacity(0.9), radius: 2, x: 0, y: 1) // readable on any wallpaper
        .background(DragHandle(tint: Settings.opacity ?? theme.tint))
        .environment(\.colorScheme, .dark)
        .fixedSize(horizontal: false, vertical: true)
    }
}


// HoverArea tells when the mouse is over the view, the app active or not
// (SwiftUI's onHover only works in the active app; a widget never is).
struct HoverArea: NSViewRepresentable {
    @Binding var hover: Bool
    final class V: NSView {
        var changed: (Bool) -> Void = { _ in }
        private var timer: Timer?
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if trackingAreas.isEmpty { // one, following the view (inVisibleRect)
                addTrackingArea(NSTrackingArea(rect: .zero, options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect], owner: self))
            }
        }
        override func mouseEntered(with e: NSEvent) {
            changed(true)
            // An exit is lost when the row lays itself out again (its
            // buttons shown): watch the mouse until it is out.
            timer?.invalidate()
            timer = Timer.scheduledTimer(withTimeInterval: 0.2, repeats: true) { [weak self] t in
                guard let self, self.window != nil else { t.invalidate(); return }
                if !self.inside {
                    t.invalidate()
                    self.changed(false)
                }
            }
        }
        override func mouseExited(with e: NSEvent) {
            if inside { return } // a row laid out again sends exits while the mouse is still on it
            timer?.invalidate()
            changed(false)
        }
        private var inside: Bool {
            guard let w = window else { return false }
            return bounds.contains(convert(w.mouseLocationOutsideOfEventStream, from: nil))
        }
        override func hitTest(_ p: NSPoint) -> NSView? { nil } // clicks go to the row
    }
    func makeNSView(context: Context) -> V { let v = V(); v.changed = { hover = $0 }; return v }
    func updateNSView(_ v: V, context: Context) { v.changed = { hover = $0 } }
}

// DragHandle moves the window when dragged: everywhere but the mails and
// buttons. It is filled, barely: the window server lets clicks on fully
// transparent pixels through to the desktop.
struct DragHandle: NSViewRepresentable {
    var tint: CGFloat = 0 // the theme's panel (its tint; the window blurs behind it), drawn here so it drags too
    final class V: NSView {
        var tint: CGFloat = 0 { didSet { if tint != oldValue { needsDisplay = true } } }
        override func draw(_ r: NSRect) {
            // Barely filled at least: clicks on clear pixels go to the desktop.
            NSColor(red: 0x39 / 255.0, green: 0x39 / 255.0, blue: 0x39 / 255.0, alpha: max(tint, 0.02)).setFill()
            NSBezierPath(roundedRect: bounds, xRadius: panelRadius, yRadius: panelRadius).fill()
        }
        override var mouseDownCanMoveWindow: Bool { true }
        override func mouseDown(with e: NSEvent) { window?.performDrag(with: e) }
    }
    func makeNSView(context: Context) -> V { let v = V(); v.tint = tint; return v }
    func updateNSView(_ v: V, context: Context) { v.tint = tint }
}

// blurBehind blurs what is behind the window by radius points, as kitty's
// background_blur does (the private CGS call kitty uses; nothing if gone).
@MainActor func blurBehind(_ w: NSWindow, radius: Int) {
    typealias Conn = @convention(c) () -> UInt32
    typealias Blur = @convention(c) (UInt32, Int, Int32) -> Int32
    guard let h = dlopen(nil, RTLD_NOW),
          let c = dlsym(h, "CGSMainConnectionID") ?? dlsym(h, "SLSMainConnectionID"),
          let b = dlsym(h, "CGSSetWindowBackgroundBlurRadius") ?? dlsym(h, "SLSSetWindowBackgroundBlurRadius")
    else { return }
    _ = unsafeBitCast(b, to: Blur.self)(unsafeBitCast(c, to: Conn.self)(), w.windowNumber, Int32(radius))
}

// MARK: window

// Host takes the first click: the widget's app is never active, and a
// click that only activated it would be lost.
final class Host<V: View>: NSHostingView<V> {
    override func acceptsFirstMouse(for e: NSEvent?) -> Bool { true }
}

// DesktopWindow sits on the desktop, under every window, on every Space;
// dragged by its background, it keeps its place across launches.
final class DesktopWindow: NSWindow {
    override var canBecomeKey: Bool { true }
    // Its rounded shape for the window server (the AppKit hook titled
    // windows get theirs from): the blur behind follows it too.
    @objc var _cornerMask: NSImage? {
        let r = panelRadius, d = r * 2 + 1
        let img = NSImage(size: NSSize(width: d, height: d), flipped: false) { rect in
            NSColor.black.setFill()
            NSBezierPath(roundedRect: rect, xRadius: r, yRadius: r).fill()
            return true
        }
        img.capInsets = NSEdgeInsets(top: r, left: r, bottom: r, right: r)
        img.resizingMode = .stretch
        return img
    }
}

let panelRadius: CGFloat = 14

@main @MainActor
final class App: NSObject, NSApplicationDelegate {
    var windows: [CGDirectDisplayID: DesktopWindow] = [:] // one per display
    let model = Model()

    static func main() {
        // One widget only: two (one from its agent, one opened) each put a
        // window on every display and both saved their places under the
        // same names, each over the other's. Exit 0, so a KeepAlive agent
        // does not start it again.
        let me = NSRunningApplication.current
        if let bid = Bundle.main.bundleIdentifier,
           NSRunningApplication.runningApplications(withBundleIdentifier: bid).contains(where: { $0 != me && !$0.isTerminated }) {
            exit(0)
        }
        let app = NSApplication.shared
        let d = App()
        app.delegate = d
        app.setActivationPolicy(.accessory) // no Dock icon, no menu bar
        app.run()
    }

    func applicationDidFinishLaunching(_ n: Notification) {
        layout()
        // Displays plugged in or out: a widget on each one there is.
        NotificationCenter.default.addObserver(forName: NSApplication.didChangeScreenParametersNotification, object: nil, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { self?.layout() }
        }
        model.start()
        Timer.scheduledTimer(withTimeInterval: 0.5, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.windows.values.forEach { self?.fit($0) } }
        }
    }

    // layout puts a widget on every display, and takes it off displays
    // gone. Each keeps its own place (the main display's under the name it
    // always had).
    func layout() {
        var seen = Set<CGDirectDisplayID>()
        for screen in NSScreen.screens {
            guard let id = screen.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? CGDirectDisplayID else { continue }
            seen.insert(id)
            if windows[id] == nil {
                windows[id] = makeWindow(on: screen, id: id)
            }
        }
        for (id, w) in windows where !seen.contains(id) {
            w.orderOut(nil)
            windows[id] = nil
        }
    }

    func makeWindow(on screen: NSScreen, id: CGDirectDisplayID) -> DesktopWindow {
        let host = Host(rootView: WidgetView(model: model))
        // Only fit sizes the window: left to itself the hosting view resizes
        // it with the top-left corner fixed, so it grew downward, off screen.
        host.sizingOptions = [.intrinsicContentSize] // measured (fittingSize), not .preferredContentSize
        let window = DesktopWindow(contentRect: NSRect(x: 0, y: 0, width: 360, height: 300),
                                   styleMask: [.borderless], backing: .buffered, defer: false)
        window.contentView = host
        window.isOpaque = false
        window.backgroundColor = .clear
        window.hasShadow = false
        window.level = NSWindow.Level(rawValue: Int(CGWindowLevelForKey(.desktopIconWindow)) + 1)
        window.collectionBehavior = [.canJoinAllSpaces, .stationary, .ignoresCycle]
        window.isMovableByWindowBackground = true
        let name = frameName(id)
        // Its place is read back by hand: setFrameUsingName keeps a
        // borderless (not resizable) window's height, 300 here, and its top
        // edge, so the bottom edge came back 190 points low and fit pushed
        // it up off the screen's bottom; on a second display it failed
        // outright. The saved frame is "x y w h  screen x y w h".
        let kept = UserDefaults.standard.string(forKey: "NSWindow Frame \(name)")?
            .split(separator: " ").compactMap { Double($0) } ?? []
        // The name first: setting it moves the window to the frame saved
        // (onto the window's own screen, the main one, mangled), and the
        // frame set next is the one kept.
        window.setFrameAutosaveName(name) // saves each move from here on
        let v = screen.visibleFrame
        if kept.count >= 4, case let f = NSRect(x: kept[0], y: kept[1], width: kept[2], height: kept[3]), v.intersects(f) {
            window.setFrame(f, display: false)
        } else {
            window.setFrameTopLeftPoint(NSPoint(x: v.maxX - 360 - 160, y: v.maxY - 40)) // left of the desktop icons
        }
        window.orderFront(nil)
        blurBehind(window, radius: theme.blur)
        // Keep the bottom edge where it is as the content grows.
        host.postsFrameChangedNotifications = true
        NotificationCenter.default.addObserver(forName: NSView.frameDidChangeNotification, object: host, queue: .main) { [weak self, weak window] _ in
            MainActor.assumeIsolated { if let window { self?.fit(window) } }
        }
        return window
    }

    // frameName is where a display's widget keeps its place: by the
    // display's UUID, which outlives a restart (its CGDirectDisplayID does
    // not: a second display came back as 2, then 3, and its widget lost its
    // place). A place kept under the old names (mailsync-widget for the
    // main display, mailsync-widget-<id> for the others) is carried over.
    func frameName(_ id: CGDirectDisplayID) -> String {
        let old = id == CGMainDisplayID() ? "mailsync-widget" : "mailsync-widget-\(id)"
        guard let uuid = CGDisplayCreateUUIDFromDisplayID(id)?.takeRetainedValue(),
              let s = CFUUIDCreateString(nil, uuid) as String? else { return old }
        let name = "mailsync-widget-\(s)"
        let d = UserDefaults.standard
        if d.string(forKey: "NSWindow Frame \(name)") == nil,
           let kept = d.string(forKey: "NSWindow Frame \(old)") {
            d.set(kept, forKey: "NSWindow Frame \(name)")
        }
        return name
    }

    // fit sizes the window to the panel, its bottom edge fixed, on its
    // screen.
    func fit(_ window: NSWindow) {
        guard let host = window.contentView else { return }
        let want = host.fittingSize
        var f = window.frame
        if abs(f.height - want.height) < 1 && abs(f.width - want.width) < 1 { return }
        f.size = want // the bottom edge stays put: it grows and shrinks upward
        if let v = (window.screen ?? NSScreen.main)?.visibleFrame { // kept on the screen as it grows
            f.origin.x = min(max(f.origin.x, v.minX), v.maxX - f.width)
            f.origin.y = max(min(f.origin.y, v.maxY - f.height), v.minY)
        }
        window.setFrame(f, display: true)
    }
}
