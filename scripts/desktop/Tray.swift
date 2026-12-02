import AppKit

final class Tray: NSObject, NSApplicationDelegate {
    let applicationName: String
    let controlURL: URL
    let endpoint: URL
    let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let state = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    var timer: Timer?

    init(applicationName: String, controlURL: URL, endpoint: URL) {
        self.applicationName = applicationName
        self.controlURL = controlURL
        self.endpoint = endpoint
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let menu = NSMenu()
        state.title = applicationName
        menu.addItem(state)
        menu.addItem(.separator())
        let open = NSMenuItem(title: "Open control center", action: #selector(openCenter), keyEquivalent: "o")
        open.target = self
        menu.addItem(open)
        let quit = NSMenuItem(title: "Quit \(applicationName)", action: #selector(quitApp), keyEquivalent: "q")
        quit.target = self
        menu.addItem(quit)
        item.menu = menu
        item.button?.image = NSImage(systemSymbolName: "square.grid.2x2", accessibilityDescription: applicationName)
        item.button?.toolTip = applicationName
        refresh()
        timer = Timer.scheduledTimer(withTimeInterval: 3, repeats: true) { [weak self] _ in self?.refresh() }
    }

    @objc func openCenter() { NSWorkspace.shared.open(controlURL) }

    @objc func quitApp() {
        var request = URLRequest(url: endpoint, timeoutInterval: 3)
        request.httpMethod = "POST"
        URLSession.shared.dataTask(with: request) { _, _, _ in
            DispatchQueue.main.async { NSApp.terminate(nil) }
        }.resume()
    }

    func refresh() {
        let request = URLRequest(url: endpoint, timeoutInterval: 2)
        URLSession.shared.dataTask(with: request) { [weak self] data, _, _ in
            let result = data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: String] }
            let status = result?["state"] ?? "Unavailable"
            DispatchQueue.main.async {
                guard let self else { return }
                self.state.title = status
                self.item.button?.toolTip = "\(self.applicationName) · \(status)"
            }
        }.resume()
    }
}

guard CommandLine.arguments.count == 4,
      let control = URL(string: CommandLine.arguments[2]),
      let api = URL(string: CommandLine.arguments[3]) else { exit(2) }
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let tray = Tray(applicationName: CommandLine.arguments[1], controlURL: control, endpoint: api)
app.delegate = tray
app.run()
