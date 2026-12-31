import AppKit
import Foundation

final class VibarrMenuBarApp: NSObject, NSApplicationDelegate {
    private var statusItem: NSStatusItem!
    private var statusMenuItem: NSMenuItem!
    private var restartMenuItem: NSMenuItem!
    private var quitMenuItem: NSMenuItem!

    private var serverProcess: Process?
    private var adoptedPID: pid_t?
    private var logHandle: FileHandle?
    private var managedExternally = false
    private var isQuitting = false

    private let port: String
    private let baseURL: String
    private let configDir: String
    private let logFile: String
    private let pidFile: String
    private let vibarrBinary: String
    private let appVersion: String

    override init() {
        let env = ProcessInfo.processInfo.environment
        let home = FileManager.default.homeDirectoryForCurrentUser.path

        if let customPort = env["VIBARR_PORT"], !customPort.isEmpty {
            self.port = customPort
        } else {
            self.port = "9705"
        }
        self.baseURL = "http://127.0.0.1:\(self.port)"

        if let customDir = env["VIBARR_CONFIG_DIR"], !customDir.isEmpty {
            self.configDir = customDir
        } else {
            self.configDir = "\(home)/Library/Application Support/Vibarr"
        }
        self.logFile = "\(self.configDir)/vibarr-app.log"
        self.pidFile = "\(self.configDir)/vibarr-app.pid"

        let exePath = Bundle.main.executablePath ?? CommandLine.arguments[0]
        let exeDir = (exePath as NSString).deletingLastPathComponent
        self.vibarrBinary = (exeDir as NSString).appendingPathComponent("vibarr")
        self.appVersion = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? ""

        super.init()
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory)
        setupStatusBar()
        ensureConfigDir()

        DispatchQueue.global(qos: .userInitiated).async {
            if self.isServerHealthy() {
                let adopted = self.readLiveAdoptedPID()
                DispatchQueue.main.async {
                    if let pid = adopted {
                        self.adoptedPID = pid
                        self.managedExternally = false
                    } else {
                        self.managedExternally = true
                    }
                    self.updateMenuState(status: "Running on 127.0.0.1:\(self.port)")
                    self.openVibarrInBrowser()
                }
            } else {
                DispatchQueue.main.async {
                    self.startServer(openBrowserWhenReady: true)
                }
            }
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        openVibarrInBrowser()
        return false
    }

    func applicationWillTerminate(_ notification: Notification) {
        isQuitting = true
        stopManagedServerSync()
    }

    private func setupStatusBar() {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)

        if let button = statusItem.button {
            button.toolTip = appVersion.isEmpty ? "Vibarr" : "Vibarr v\(appVersion)"
            if let icon = loadMenuBarIcon() {
                button.image = icon
                button.imagePosition = .imageOnly
            } else {
                button.title = "V"
            }
        }

        let menu = NSMenu()

        let headerTitle = appVersion.isEmpty ? "Vibarr" : "Vibarr v\(appVersion)"
        let headerItem = NSMenuItem(title: headerTitle, action: nil, keyEquivalent: "")
        headerItem.isEnabled = false
        menu.addItem(headerItem)

        statusMenuItem = NSMenuItem(title: "Starting…", action: nil, keyEquivalent: "")
        statusMenuItem.isEnabled = false
        menu.addItem(statusMenuItem)

        menu.addItem(NSMenuItem.separator())

        let openItem = NSMenuItem(title: "Open Vibarr", action: #selector(handleOpenVibarr), keyEquivalent: "o")
        openItem.target = self
        menu.addItem(openItem)

        let logItem = NSMenuItem(title: "View Log File", action: #selector(handleOpenLog), keyEquivalent: "l")
        logItem.target = self
        menu.addItem(logItem)

        menu.addItem(NSMenuItem.separator())

        restartMenuItem = NSMenuItem(title: "Restart Server", action: #selector(handleRestart), keyEquivalent: "r")
        restartMenuItem.target = self
        menu.addItem(restartMenuItem)

        quitMenuItem = NSMenuItem(title: "Quit Vibarr", action: #selector(handleQuit), keyEquivalent: "q")
        quitMenuItem.target = self
        menu.addItem(quitMenuItem)

        statusItem.menu = menu
    }

    private func loadMenuBarIcon() -> NSImage? {
        if let resPath = Bundle.main.resourcePath {
            let candidates = [
                (resPath as NSString).appendingPathComponent("MenuBarIcon.png"),
                (resPath as NSString).appendingPathComponent("Vibarr.icns"),
            ]
            for path in candidates {
                if let img = NSImage(contentsOfFile: path) {
                    img.size = NSSize(width: 18, height: 18)
                    img.isTemplate = false
                    return img
                }
            }
        }
        return nil
    }

    private func updateMenuState(status: String) {
        statusMenuItem.title = status
        restartMenuItem.isHidden = managedExternally
        quitMenuItem.title = managedExternally ? "Quit Menu Bar" : "Quit Vibarr"
    }

    private func ensureConfigDir() {
        let fm = FileManager.default
        if !fm.fileExists(atPath: configDir) {
            try? fm.createDirectory(atPath: configDir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        }
    }

    private func rotateLogIfNeeded() {
        let fm = FileManager.default
        if let attrs = try? fm.attributesOfItem(atPath: logFile),
           let size = attrs[.size] as? NSNumber,
           size.int64Value > 10 * 1024 * 1024 {
            let backup = "\(logFile).1"
            try? fm.removeItem(atPath: backup)
            try? fm.moveItem(atPath: logFile, toPath: backup)
        }
    }

    private func startServer(openBrowserWhenReady: Bool) {
        ensureConfigDir()
        rotateLogIfNeeded()

        let fm = FileManager.default
        if !fm.fileExists(atPath: logFile) {
            fm.createFile(atPath: logFile, contents: nil, attributes: [.posixPermissions: 0o600])
        }

        let handle = FileHandle(forWritingAtPath: logFile)
        handle?.seekToEndOfFile()
        self.logHandle = handle

        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: vibarrBinary)
        proc.arguments = ["--no-browser"]

        var env = ProcessInfo.processInfo.environment
        let defaultPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
        if let existingPath = env["PATH"], !existingPath.isEmpty {
            env["PATH"] = "\(defaultPath):\(existingPath)"
        } else {
            env["PATH"] = defaultPath
        }
        proc.environment = env

        if let h = handle {
            proc.standardOutput = h
            proc.standardError = h
        }
        proc.standardInput = FileHandle.nullDevice

        proc.terminationHandler = { [weak self] terminated in
            DispatchQueue.main.async {
                guard let self = self else { return }
                self.logHandle?.closeFile()
                self.logHandle = nil
                if self.serverProcess === terminated {
                    self.serverProcess = nil
                }
                if !self.isQuitting {
                    self.updateMenuState(status: "Stopped (exit \(terminated.terminationStatus))")
                }
            }
        }

        do {
            try proc.run()
            self.serverProcess = proc
            self.adoptedPID = nil
            self.managedExternally = false
            try? "\(proc.processIdentifier)\n".write(toFile: self.pidFile, atomically: true, encoding: .utf8)
            self.updateMenuState(status: "Starting on 127.0.0.1:\(self.port)…")
        } catch {
            self.updateMenuState(status: "Failed to start server")
            return
        }

        DispatchQueue.global(qos: .userInitiated).async {
            for _ in 0..<240 {
                if self.isQuitting { return }
                if self.isServerHealthy() {
                    DispatchQueue.main.async {
                        self.updateMenuState(status: "Running on 127.0.0.1:\(self.port)")
                        if openBrowserWhenReady {
                            self.openVibarrInBrowser()
                        }
                    }
                    return
                }
                if self.serverProcess?.isRunning == false {
                    return
                }
                Thread.sleep(forTimeInterval: 0.25)
            }
            DispatchQueue.main.async {
                if self.serverProcess?.isRunning == true {
                    self.updateMenuState(status: "Starting on 127.0.0.1:\(self.port) (slow)…")
                }
            }
        }
    }

    private func readLiveAdoptedPID() -> pid_t? {
        guard let raw = try? String(contentsOfFile: pidFile, encoding: .utf8),
              let pid = pid_t(raw.trimmingCharacters(in: .whitespacesAndNewlines)),
              pid > 1,
              kill(pid, 0) == 0 else {
            return nil
        }
        var pathBuf = [CChar](repeating: 0, count: 4096)
        let len = proc_pidpath(pid, &pathBuf, UInt32(pathBuf.count))
        guard len > 0 else { return nil }
        let procPath = String(cString: pathBuf)
        guard procPath == vibarrBinary || procPath.hasSuffix("/vibarr") else {
            return nil
        }
        return pid
    }

    private func stopManagedServerSync() {
        if let proc = serverProcess, proc.isRunning {
            proc.terminate() // SIGTERM for graceful SQLite WAL checkpoint & shutdown (9s server budget)
            let deadline = Date().addingTimeInterval(12.0)
            while proc.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if proc.isRunning {
                kill(proc.processIdentifier, SIGKILL)
            }
        } else if let pid = adoptedPID, kill(pid, 0) == 0 {
            kill(pid, SIGTERM)
            let deadline = Date().addingTimeInterval(12.0)
            while kill(pid, 0) == 0 && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if kill(pid, 0) == 0 {
                kill(pid, SIGKILL)
            }
        }
        serverProcess = nil
        adoptedPID = nil
        try? FileManager.default.removeItem(atPath: pidFile)
        logHandle?.closeFile()
        logHandle = nil
    }

    private func isServerHealthy() -> Bool {
        guard let url = URL(string: "\(baseURL)/api/v1/health") else { return false }
        var req = URLRequest(url: url, timeoutInterval: 1.5)
        req.httpMethod = "GET"
        let sem = DispatchSemaphore(value: 0)
        var ok = false
        URLSession.shared.dataTask(with: req) { _, resp, _ in
            if let http = resp as? HTTPURLResponse, (200...299).contains(http.statusCode) {
                ok = true
            }
            sem.signal()
        }.resume()
        _ = sem.wait(timeout: .now() + 2.0)
        return ok
    }

    private func setupRequired() -> Bool {
        guard let url = URL(string: "\(baseURL)/api/v1/auth/status") else { return false }
        var req = URLRequest(url: url, timeoutInterval: 1.5)
        req.httpMethod = "GET"
        let sem = DispatchSemaphore(value: 0)
        var required = false
        URLSession.shared.dataTask(with: req) { data, _, _ in
            if let data = data, let body = String(data: data, encoding: .utf8) {
                required = body.contains("\"setup_required\":true")
            }
            sem.signal()
        }.resume()
        _ = sem.wait(timeout: .now() + 2.0)
        return required
    }

    private func latestSetupToken() -> String? {
        guard let content = try? String(contentsOfFile: logFile, encoding: .utf8) else { return nil }
        let marker = "[auth] One-time Setup Token"
        var lastToken: String?
        for line in content.components(separatedBy: .newlines) {
            guard line.hasPrefix(marker), let colon = line.range(of: ": ") else { continue }
            let candidate = String(line[colon.upperBound...]).trimmingCharacters(in: .whitespacesAndNewlines)
            if !candidate.isEmpty && candidate.range(of: "^[A-Za-z0-9._~-]+$", options: .regularExpression) != nil {
                lastToken = candidate
            }
        }
        return lastToken
    }

    private func openVibarrInBrowser() {
        DispatchQueue.global(qos: .userInitiated).async {
            var target = self.baseURL
            if self.setupRequired(), let token = self.latestSetupToken() {
                target = "\(self.baseURL)/#setup=\(token)"
            }
            guard let url = URL(string: target) else { return }
            DispatchQueue.main.async {
                NSWorkspace.shared.open(url)
            }
        }
    }

    @objc private func handleOpenVibarr() {
        openVibarrInBrowser()
    }

    @objc private func handleOpenLog() {
        ensureConfigDir()
        if FileManager.default.fileExists(atPath: logFile) {
            NSWorkspace.shared.open(URL(fileURLWithPath: logFile))
        } else {
            NSWorkspace.shared.selectFile(nil, inFileViewerRootedAtPath: configDir)
        }
    }

    @objc private func handleRestart() {
        guard !managedExternally else { return }
        updateMenuState(status: "Restarting…")
        DispatchQueue.global(qos: .userInitiated).async {
            self.stopManagedServerSync()
            DispatchQueue.main.async {
                self.startServer(openBrowserWhenReady: false)
            }
        }
    }

    @objc private func handleQuit() {
        isQuitting = true
        updateMenuState(status: "Stopping Vibarr…")
        DispatchQueue.global(qos: .userInitiated).async {
            self.stopManagedServerSync()
            DispatchQueue.main.async {
                NSApp.terminate(nil)
            }
        }
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let delegate = VibarrMenuBarApp()
app.delegate = delegate
app.run()
