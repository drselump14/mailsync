// mailsync widget: the Inbox on the desktop of every display, under every
// window: how many mails need you, the overview the local model made, then
// the mail grouped by the step suggested, one line each (its summary on hover); SPAM and ARCHIVE
// folded to their senders (click a title to fold or show a group). Click
// a mail to open it in the mail TUI; hover for the step, Archive and
// more, or a title for its whole group. A step waits 8 s (Undo) before
// it is done. Drag it anywhere but a mail; each display's stays where left.
//
// It reads `mailsync inbox --json` (cache only, no model asked) every
// 20 s and after each action. Settings (defaults write
// local.mailsync.widget KEY VALUE):
//   config   mailsync config file (default: mailsync's own)
//   limit    mails shown (default: all), grouped by the step suggested
//            (todo, read, unsubscribe, spam, archive, none), newest
//            first in each: the more pressing groups get the room
//   height   the widget's height in points (default 276, the wx widget's); what
//            does not fit scrolls
//   mailsync path of the mailsync binary (default: found in PATH dirs)
//   theme    classic (default) or graphite: see Theme
//   opacity  the panel's, 0 to 1 (default 0: none, the text on the wallpaper)
//   blur     the blur radius of what is behind it (default 0: none; 8 is kitty's)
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
    static var limit: Int { let n = d.integer(forKey: "limit"); return n > 0 ? n : Int.max }
    static var blur: Int { d.integer(forKey: "blur") } // 0: none
    static var height: CGFloat { let h = d.double(forKey: "height"); return h >= 120 ? h : 276 }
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
    @Published var pending: Pending? // the last step taken, done in undoWait (Undo takes it back)
    private var pendGen = 0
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

    // act takes a step on mail with mailsync act (as mailsync tui would:
    // Todoist, sync, history); unsubscribe and spam ask first. Marking read
    // is done at once; the rest waits undoWait, out of the list, so Undo
    // can take it back (the step before is done first).
    func act(_ step: String, _ ms: [Mail]) {
        guard let m = ms.first else { return }
        let real = step == "accept" ? (m.action ?? "") : step
        if real == "unsubscribe" || real == "spam" {
            NSApp.activate(ignoringOtherApps: true)
            let a = NSAlert()
            let who = ms.count == 1 ? m.from : "\(ms.count) mails"
            a.messageText = real == "spam" ? "Move \(ms.count == 1 ? "it" : who) to spam?" : "Unsubscribe from \(who)?"
            a.informativeText = real == "spam"
                ? (ms.count == 1 ? "\(m.from): \(m.subject)\n" : "") + "Moved to the spam folder on the server."
                : (ms.count == 1 ? "\(m.subject)\n" : "") + "The mail is archived once done."
            a.addButton(withTitle: real == "spam" ? "Spam" : "Unsubscribe")
            a.addButton(withTitle: "Cancel")
            if a.runModal() != .alertFirstButtonReturn { return }
        }
        if real == "read" || real == "open" || real == "" { // nothing to take back: at once
            runNow(step, ms)
            return
        }
        flush()
        pendGen += 1
        let g = pendGen
        pending = Pending(step: step, mails: ms, gen: g, what: "\(pastTense[real] ?? real) \(ms.count)")
        DispatchQueue.main.asyncAfter(deadline: .now() + undoWait) { [weak self] in
            if self?.pending?.gen == g { self?.flush() }
        }
    }

    // hidden: the mail is out of the list while its step waits.
    func hidden(_ m: Mail) -> Bool { pending?.mails.contains(m) ?? false }

    func undo() { pending = nil }

    // flush does the step waiting, if any.
    func flush() {
        guard let p = pending else { return }
        pending = nil
        runNow(p.step, p.mails)
    }

    // flushNow does the step waiting before the widget quits.
    func flushNow() {
        guard let p = pending else { return }
        pending = nil
        for m in p.mails {
            let pr = Process()
            pr.executableURL = URL(fileURLWithPath: Settings.mailsync)
            pr.arguments = (Settings.config.map { ["-c", $0] } ?? []) + ["act", p.step, m.id]
            var env = ProcessInfo.processInfo.environment
            env["PATH"] = Settings.path
            pr.environment = env
            try? pr.run()
            pr.waitUntilExit()
        }
    }

    private func runNow(_ step: String, _ ms: [Mail]) {
        for m in ms { busy.insert(m.id) }
        Task {
            for m in ms {
                let (_, why, ok) = await runFull(["act", step, m.id])
                busy.remove(m.id)
                if !ok {
                    error = "\(step): " + why.trimmingCharacters(in: .whitespacesAndNewlines).replacingOccurrences(of: "error: ", with: "")
                }
            }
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

// undoWait is how long a step waits to be done (Undo takes it back).
let undoWait = 8.0

struct Pending { let step: String; let mails: [Mail]; let gen: Int; let what: String }

let pastTense = ["archive": "archived", "todo": "todo", "unsubscribe": "unsubscribing", "spam": "spam"]

func sh(_ s: String) -> String { "'" + s.replacingOccurrences(of: "'", with: "'\\''") + "'" }
func appleScript(_ s: String) -> String {
    "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
}

// MARK: view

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

// Theme is the widget's look, chosen with `defaults write
// local.mailsync.widget theme NAME`:
//   classic   the Übersicht widget it replaces: monospace, a red
//             count, yellow subjects, grey senders (the default)
//   graphite  the system font, white subjects
// Both straight on the wallpaper: no panel (opacity sets one), no blur.
struct Theme {
    let monospaced: Bool
    let tint: CGFloat // the panel's opacity (#393939, kitty's background)
    let count, icon, dot, label, sec, ter, overview, from, subject: Color
    func font(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font {
        .system(size: size, weight: weight, design: monospaced ? .monospaced : .default)
    }
    static let classic = Theme(monospaced: true, tint: 0,
        count: hex(0xef4444), icon: hex(0xef4444), dot: hex(0xef4444), label: .white, sec: hex(0x9ca3af),
        ter: hex(0x9ca3af), overview: hex(0xd4d4d4), from: hex(0x9ca3af), subject: hex(0xfacc15))
    static let graphite = Theme(monospaced: false, tint: 0,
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

// foldedAtFirst: the groups shown as one line of senders to start with.
let foldedAtFirst: Set<String> = ["spam", "archive"]

struct GroupHead: View {
    let group: Group
    let folded: Bool
    let toggle: () -> Void
    @ObservedObject var model: Model
    @State private var hover = false
    var body: some View {
        let key = group.key
        let (name, color) = steps[key] ?? ("NO SUGGESTION", Color.gray)
        VStack(alignment: .leading, spacing: 2) {
            HStack(spacing: 6) {
                Text(groupName[key] ?? name).font(mono(10, .bold)).foregroundStyle(color)
                Text(group.mails.count < group.total ? "\(group.mails.count) of \(group.total)" : "\(group.total)")
                    .font(mono(10)).foregroundStyle(theme.ter)
                Rectangle().fill(color.opacity(0.35)).frame(height: 1)
                if hover, let take = takeAll[key] { // the whole group, in one click
                    Button("✓ \(take) all") { model.act(key, group.mails) }.buttonStyle(Chip(tint: color))
                        .help("\(stepVerb[key] ?? key): every mail of the group shown (Undo for 8 s)")
                } else if folded {
                    Text("show").font(mono(9)).foregroundStyle(theme.ter)
                }
            }
            if folded {
                Text(senders(group.mails)).font(mono(11)).foregroundStyle(theme.from).lineLimit(1)
                    .padding(.leading, 10)
            }
        }
        .padding(.top, 4).padding(.horizontal, 8).padding(.vertical, 2)
        .contentShape(Rectangle())
        .background(HoverArea(hover: $hover))
        .onTapGesture { toggle() }
        .help(folded ? "Show the group" : "Fold the group")
    }
}

// takeAll is the group button's word, for the groups taken as a whole.
let takeAll = ["todo": "Todo", "unsubscribe": "Unsubscribe", "spam": "Spam", "archive": "Archive"]

// senders says who a folded group's mail is from, most first.
func senders(_ ms: [Mail]) -> String {
    var n: [String: Int] = [:]
    var who: [String] = []
    for m in ms {
        if n[m.from] == nil { who.append(m.from) }
        n[m.from, default: 0] += 1
    }
    let top = who.enumerated().sorted { (n[$0.1]!, -$0.0) > (n[$1.1]!, -$1.0) }.map(\.1)
    var parts = top.prefix(3).map { n[$0]! > 1 ? "\($0) \(n[$0]!)" : $0 }
    if top.count > 3 { parts.append("+\(top.count - 3) more") }
    return parts.joined(separator: " · ")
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
                        Button("✓ " + (acceptLabel[a] ?? name.capitalized)) { model.act("accept", [mail]) }
                            .buttonStyle(Chip(tint: color))
                            .help("Accept the suggestion: \(stepVerb[a] ?? a)")
                    }
                    if mail.action != "archive" {
                        Button("Archive") { model.act("archive", [mail]) }.buttonStyle(Chip())
                    }
                    Menu {
                        Button("Open") { model.open(mail) }
                        Button("Todo") { model.act("todo", [mail]) }
                        Button(mail.unread ? "Mark read" : "Mark unread") { model.act("read", [mail]) }
                        Divider()
                        Button("Unsubscribe…") { model.act("unsubscribe", [mail]) }
                        Button("Spam…") { model.act("spam", [mail]) }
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
    @State private var toggled: Set<String> = [] // groups folded or shown by hand

    func folded(_ key: String) -> Bool { foldedAtFirst.contains(key) != toggled.contains(key) }

    var body: some View {
        SwiftUI.Group {
            if model.inbox?.messages.isEmpty == true { // nothing to scroll: Inbox zero fills the room
                content
                    .padding(.horizontal, 14).padding(.vertical, 20)
            } else {
                ScrollView(.vertical, showsIndicators: false) {
                    content
                        .padding(.horizontal, 14).padding(.vertical, 20)
                        .frame(maxWidth: .infinity, minHeight: Settings.height, alignment: .topLeading)
                        .background(DragHandle()) // drags from anywhere but a mail, scrolled or not
                }
            }
        }
        .overlay(alignment: .bottom) { undoBar }
        .frame(width: 360, height: Settings.height, alignment: .top) // a medium macOS desktop widget (Weather) is 360
        .background(DragHandle(tint: Settings.opacity ?? theme.tint))
        .clipShape(RoundedRectangle(cornerRadius: panelRadius))
        .environment(\.colorScheme, .dark)
    }

    // undoBar: the step waiting, and Undo.
    @ViewBuilder var undoBar: some View {
        if let p = model.pending {
            HStack(spacing: 10) {
                Text("✓ " + p.what).font(mono(11, .semibold)).foregroundStyle(hex(0x22c55e))
                Spacer()
                Button("Undo") { model.undo() }.buttonStyle(Chip(tint: theme.subject))
            }
            .padding(.horizontal, 12).padding(.vertical, 6)
            .background(Capsule().fill(Color.black.opacity(0.75)))
            .padding(.horizontal, 14).padding(.bottom, 8)
        }
    }

    var content: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Image(systemName: "envelope.fill").foregroundStyle(theme.icon)
                if let ib = model.inbox {
                    Text("\(ib.unread)").font(mono(19, .bold)).foregroundStyle(theme.count)
                    Text("unread").foregroundStyle(theme.label)
                    let need = ib.messages.filter { ($0.action == "todo" || $0.action == "open") && !model.hidden($0) }.count
                    if need > 0 {
                        Text("· ✦ \(need) need you").foregroundStyle(steps["todo"]!.1)
                            .help(ib.messages.filter { $0.action == "todo" || $0.action == "open" }
                                .map { "\($0.from): \($0.summary ?? $0.subject)" }.joined(separator: "\n"))
                    }
                    Text("· \(ib.count)").foregroundStyle(theme.ter)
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
                if !ov.isEmpty && !ib.messages.isEmpty {
                    Text(ov).font(mono(12)).foregroundStyle(theme.overview).lineSpacing(2)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .allowsHitTesting(false) // dragged by, like the space around it
                }
                if ib.messages.isEmpty {
                    Text("Inbox zero 🎉").font(mono(16, .semibold)).foregroundStyle(theme.ter)
                        .frame(maxWidth: .infinity, maxHeight: .infinity) // centred in what is left
                        .allowsHitTesting(false) // dragged by, like the space around it
                }
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(groups(ib.messages.filter { !model.hidden($0) }, limit: Settings.limit), id: \.key) { g in
                        GroupHead(group: g, folded: folded(g.key), toggle: {
                            if toggled.contains(g.key) { toggled.remove(g.key) } else { toggled.insert(g.key) }
                        }, model: model)
                        if !folded(g.key) {
                            ForEach(g.mails) { MailRow(mail: $0, model: model) }
                        }
                    }
                    let more = ib.messages.count - min(ib.messages.count, Settings.limit)
                    if more > 0 {
                        Text("+\(more) more in the Inbox").font(mono(10)).foregroundStyle(theme.ter).padding(.leading, 8)
                    }
                }
            }
        }
        .shadow(color: .black.opacity(0.9), radius: 2, x: 0, y: 1) // readable on any wallpaper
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
    var tint: CGFloat = 0 // the theme's panel (its tint), drawn here so it drags too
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
    var displayID: CGDirectDisplayID = 0 // the display it belongs to
    var placeKey = ""                  // where its place is kept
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
    var term: DispatchSourceSignal?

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
        // Quit or stopped by its agent (SIGTERM): the step waiting is done first.
        signal(SIGTERM, SIG_IGN)
        let src = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        src.setEventHandler { [weak self] in
            MainActor.assumeIsolated { self?.model.flushNow() }
            exit(0)
        }
        src.resume()
        term = src
    }

    func applicationWillTerminate(_ n: Notification) { model.flushNow() }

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
        host.sizingOptions = [] // a fixed size: the mails scroll inside
        let size = NSSize(width: 360, height: Settings.height)
        let window = DesktopWindow(contentRect: NSRect(origin: .zero, size: size),
                                   styleMask: [.borderless], backing: .buffered, defer: false)
        window.contentView = host
        window.isOpaque = false
        window.backgroundColor = .clear
        window.hasShadow = false
        window.level = NSWindow.Level(rawValue: Int(CGWindowLevelForKey(.desktopIconWindow)) + 1)
        window.collectionBehavior = [.canJoinAllSpaces, .stationary, .ignoresCycle]
        window.isMovableByWindowBackground = true
        window.displayID = id
        window.placeKey = placeKey(id)
        window.setFrame(NSRect(origin: place(window, on: screen), size: size), display: false)
        // A move is kept only while it is on its own display: a display
        // switched off (or to another computer) has macOS move the widget
        // onto the one left before it is taken away, and AppKit's frame
        // autosave kept that place as this display's.
        NotificationCenter.default.addObserver(forName: NSWindow.didMoveNotification, object: window, queue: .main) { n in
            MainActor.assumeIsolated {
                guard let w = n.object as? DesktopWindow, let sc = w.screen,
                      sc.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? CGDirectDisplayID == w.displayID else { return }
                let f = sc.frame
                UserDefaults.standard.set("\(w.frame.minX - f.minX) \(w.frame.minY - f.minY)", forKey: w.placeKey)
            }
        }
        window.orderFront(nil)
        blurBehind(window, radius: Settings.blur)
        return window
    }

    // place is where the widget goes on screen: where it was left, from
    // the display's corner (so it holds wherever the display is arranged),
    // kept on the screen; else the top right, left of the desktop icons.
    func place(_ w: DesktopWindow, on screen: NSScreen) -> NSPoint {
        let f = screen.frame, v = screen.visibleFrame, d = UserDefaults.standard
        var p = NSPoint(x: v.maxX - 360 - 160, y: v.maxY - 40 - w.frame.height)
        if let kept = d.string(forKey: w.placeKey)?.split(separator: " ").compactMap({ Double($0) }), kept.count == 2 {
            p = NSPoint(x: f.minX + kept[0], y: f.minY + kept[1])
        } else if let old = d.string(forKey: "NSWindow Frame \(frameName(w.displayID))")?.split(separator: " ").compactMap({ Double($0) }),
                  old.count >= 6 { // AppKit's autosave: "x y w h  screen x y w h"
            p = NSPoint(x: f.minX + old[0] - old[4], y: f.minY + old[1] - old[5])
        }
        p.x = min(max(p.x, v.minX), v.maxX - w.frame.width)
        p.y = max(min(p.y, v.maxY - w.frame.height), v.minY)
        return p
    }

    // placeKey: a display's widget's place, by the display's UUID, which
    // outlives a restart (its CGDirectDisplayID does not).
    func placeKey(_ id: CGDirectDisplayID) -> String {
        guard let uuid = CGDisplayCreateUUIDFromDisplayID(id)?.takeRetainedValue(),
              let s = CFUUIDCreateString(nil, uuid) as String? else { return "place-\(id)" }
        return "place-\(s)"
    }

    // frameName is where AppKit's autosave kept a display's widget's place
    // before: read once, to carry it over.
    func frameName(_ id: CGDirectDisplayID) -> String {
        guard let uuid = CGDisplayCreateUUIDFromDisplayID(id)?.takeRetainedValue(),
              let s = CFUUIDCreateString(nil, uuid) as String? else { return "mailsync-widget-\(id)" }
        return "mailsync-widget-\(s)"
    }
}
