import QtQuick
import Quickshell
import Quickshell.Io
import qs.Commons
import "Model.js" as Model

Item {
  id: root

  property var settings: ({})
  property bool panelOpen: false

  property bool installed: false
  property bool checkedInstall: false
  property string omamoxBin: "omamox"
  property bool daemonRunning: false
  property bool refreshing: false
  property bool hasBaseImage: false
  property string defaultBaseImage: ""
  property var vms: []
  property int runningCount: 0
  property int stoppedCount: 0
  property var pool: ({ target: 0, ready: 0, warming: 0 })
  property var host: ({ memUsedBytes: 0, memTotalBytes: 0 })
  property string pendingVmName: ""
  property string actionStatus: ""
  property string lastError: ""

  readonly property int refreshIntervalSec: intSetting("refreshIntervalSec", 30, 5, 3600)
  readonly property int openRefreshIntervalSec: Math.min(5, refreshIntervalSec)
  readonly property bool canLaunchScratch: installed && daemonRunning && hasBaseImage
  readonly property bool actionBusy: actionProcess.running
  readonly property bool busy: locateProcess.running || statusProcess.running || actionProcess.running
  readonly property string statusText: Model.headerBadge(installed, daemonRunning, runningCount, pool)

  property string _locateOutput: ""
  property string _statusOutput: ""
  property string _statusError: ""
  property bool _statusFallback: false
  property bool _refreshQueued: false
  property string _actionOutput: ""
  property string _actionError: ""
  property string _vmsSig: "[]"

  function setting(name, fallback) {
    var value = settings ? settings[name] : undefined
    return value === undefined || value === null ? fallback : value
  }

  function intSetting(name, fallback, min, max) {
    var n = parseInt(String(setting(name, fallback)), 10)
    if (!isFinite(n)) n = fallback
    if (n < min) n = min
    if (n > max) n = max
    return n
  }

  function elideStatus(text) {
    var value = String(text || "").replace(/\s+/g, " ").trim()
    return value.length > 140 ? value.substring(0, 137) + "…" : value
  }

  function showActionStatus(text) {
    actionStatus = String(text || "")
    if (actionStatus !== "") actionStatusTimer.restart()
  }

  function publishVMs(next) {
    var sig = JSON.stringify(next)
    if (sig === _vmsSig) return
    _vmsSig = sig
    vms = next
  }

  function clearRuntimeState() {
    daemonRunning = false
    hasBaseImage = false
    defaultBaseImage = ""
    runningCount = 0
    stoppedCount = 0
    pool = { target: 0, ready: 0, warming: 0 }
    host = { memUsedBytes: 0, memTotalBytes: 0 }
    publishVMs([])
  }

  function refresh() {
    if (!installed) {
      if (locateProcess.running) return
      _locateOutput = ""
      refreshing = true
      locateProcess.command = ["bash", "-lc", "command -v omamox"]
      locateProcess.running = true
      return
    }
    if (statusProcess.running) {
      _refreshQueued = true
      return
    }
    pollStatus(false)
  }

  function pollStatus(useFallback) {
    _refreshQueued = false
    _statusFallback = useFallback === true
    _statusOutput = ""
    _statusError = ""
    refreshing = true
    statusProcess.command = _statusFallback
      ? [omamoxBin, "ls", "--json"]
      : [omamoxBin, "panel-status"]
    statusProcess.running = true
  }

  function applyStatus(raw) {
    var parsed = Model.parsePanelStatus(raw)
    if (!parsed.ok) {
      lastError = "Failed to parse Omamox status"
      return
    }
    daemonRunning = parsed.daemonRunning
    hasBaseImage = parsed.hasBaseImage
    defaultBaseImage = parsed.defaultBaseImage
    runningCount = parsed.runningCount
    stoppedCount = parsed.stoppedCount
    pool = parsed.pool
    host = parsed.host
    publishVMs(parsed.vms)
    lastError = ""
  }

  function execInTerminal(argv) {
    if (!argv || argv.length === 0) return
    var script = 'if command -v omarchy-launch-terminal >/dev/null 2>&1; then exec omarchy-launch-terminal -- "$@"; '
      + 'elif command -v xdg-terminal-exec >/dev/null 2>&1; then exec xdg-terminal-exec "$@"; '
      + 'else exec ghostty -e "$@"; fi'
    Quickshell.execDetached(Util.childEnvPrefix().concat(["bash", "-lc", script, "bash"]).concat(argv))
  }

  function launchScratchGliff() {
    if (!canLaunchScratch) return false
    lastError = ""
    Util.execArgv([omamoxBin, "run", "--rm", "--control"])
    showActionStatus("Launching Scratch Tiny · Control…")
    kickSettle()
    return true
  }

  function launchScratchTerminal() {
    if (!canLaunchScratch) return false
    lastError = ""
    execInTerminal([omamoxBin, "run", "--rm"])
    showActionStatus("Launching Scratch Tiny in Terminal…")
    kickSettle()
    return true
  }

  function openGliff(vmName) {
    var name = String(vmName || "").trim()
    if (!installed || name === "") return false
    lastError = ""
    Util.execArgv([omamoxBin, "control", name])
    showActionStatus("Opening Control for " + name + "…")
    return true
  }

  function openSSH(vmName) {
    var name = String(vmName || "").trim()
    if (!installed || name === "") return false
    lastError = ""
    execInTerminal([omamoxBin, "ssh", name])
    showActionStatus("Opening SSH to " + name + "…")
    return true
  }

  function startVM(vmName) {
    runVmAction(vmName, "start", "Starting " + vmName + "…")
  }

  function stopVM(vmName) {
    runVmAction(vmName, "stop", "Stopping " + vmName + "…")
  }

  function runVmAction(vmName, subcommand, message) {
    var name = String(vmName || "").trim()
    if (!installed || !daemonRunning || name === "" || actionProcess.running) return
    pendingVmName = name
    lastError = ""
    actionStatus = message
    actionStatusTimer.stop()
    _actionOutput = ""
    _actionError = ""
    actionProcess.command = [omamoxBin, subcommand, name]
    actionProcess.running = true
  }

  function openWebUI(args) {
    if (!installed) return false
    var argv = [omamoxBin, "open"]
    if (Array.isArray(args)) {
      for (var i = 0; i < args.length; i++) {
        var item = String(args[i] || "")
        if (item !== "") argv.push(item)
      }
    } else if (typeof args === "string" && args !== "") {
      argv.push(args)
    }
    lastError = ""
    Util.execArgv(argv)
    if (!daemonRunning) kickSettle()
    return true
  }

  function kickSettle() {
    settleTimer.ticks = 0
    settleTimer.restart()
    delayedRefresh.restart()
  }

  Timer {
    id: openRefreshTimer
    interval: root.openRefreshIntervalSec * 1000
    repeat: true
    running: root.panelOpen && root.installed
    onTriggered: root.refresh()
  }

  Timer {
    id: idleRefreshTimer
    interval: root.refreshIntervalSec * 1000
    repeat: true
    running: !root.panelOpen
    triggeredOnStart: true
    onTriggered: root.refresh()
  }

  Timer {
    id: delayedRefresh
    interval: 1000
    repeat: false
    onTriggered: root.refresh()
  }

  Timer {
    id: settleTimer
    property int ticks: 0
    interval: 2000
    repeat: true
    running: false
    onTriggered: {
      settleTimer.ticks += 1
      root.refresh()
      if (settleTimer.ticks >= 4) {
        settleTimer.ticks = 0
        settleTimer.running = false
      }
    }
  }

  Timer {
    id: actionStatusTimer
    interval: 2600
    repeat: false
    onTriggered: root.actionStatus = ""
  }

  Process {
    id: locateProcess
    running: false
    command: []
    stdout: StdioCollector { id: locateStdout; waitForEnd: true; onStreamFinished: root._locateOutput = text }
    onExited: function(exitCode) {
      root.checkedInstall = true
      var resolved = String(locateStdout.text || root._locateOutput || "").trim()
      if (exitCode === 0 && resolved !== "") {
        root.omamoxBin = resolved
        root.installed = true
        root.pollStatus(false)
      } else {
        root.installed = false
        root.refreshing = false
        root.clearRuntimeState()
      }
    }
  }

  Process {
    id: statusProcess
    running: false
    command: []
    stdout: StdioCollector { id: statusStdout; waitForEnd: true; onStreamFinished: root._statusOutput = text }
    stderr: StdioCollector { id: statusStderr; waitForEnd: true; onStreamFinished: root._statusError = text }
    onExited: function(exitCode) {
      var stdout = String(statusStdout.text || root._statusOutput || "")
      var stderr = String(statusStderr.text || root._statusError || "")
      if (exitCode === 0) {
        root.refreshing = false
        root.applyStatus(stdout)
      } else if (!root._statusFallback) {
        // Older omamox binary without `panel-status` — fall back to `ls --json`.
        root.pollStatus(true)
        return
      } else {
        root.refreshing = false
        root.clearRuntimeState()
        var errText = stderr || stdout
        if (errText !== "" && !Model.isDaemonOfflineError(errText)) {
          root.lastError = root.elideStatus(errText)
        } else {
          root.lastError = ""
        }
      }
      if (root._refreshQueued) root.refresh()
    }
  }

  Process {
    id: actionProcess
    running: false
    command: []
    stdout: StdioCollector { id: actionStdout; waitForEnd: true; onStreamFinished: root._actionOutput = text }
    stderr: StdioCollector { id: actionStderr; waitForEnd: true; onStreamFinished: root._actionError = text }
    onExited: function(exitCode) {
      var stdout = String(actionStdout.text || root._actionOutput || "")
      var stderr = String(actionStderr.text || root._actionError || "")
      root.pendingVmName = ""
      if (exitCode !== 0) {
        root.actionStatus = ""
        root.lastError = root.elideStatus(stderr || stdout || "Omamox command failed")
      } else {
        root.lastError = ""
        root.actionStatus = ""
      }
      root.kickSettle()
    }
  }
}
