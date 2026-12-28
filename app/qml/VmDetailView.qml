import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import Omamox 1.0

Item {
    id: root

    property var vm: App.selectedVm
    property int activeTab: 0 // 0=Terminal, 1=Desktop, 2=Snapshots, 3=Overview
    property bool agentDrawerOpen: false
    property int nextTermTabId: 1
    property int currentTermIdx: -1
    property int activeVmTabCount: 0
    property var autoOpenedVms: ({})
    property string lastHostId: App.activeHostId
    property string connectedDesktopVm: ""
    property string lastVmName: ""
    property string lastVmState: ""
    property string lastVmInstanceRun: ""

    signal requestSaveAsTemplate(string vmName)
    signal requestDeleteVm(string vmName, bool running)

    readonly property bool isRunning: vm.state === "running" || vm.state === "starting"
    readonly property bool isPaused: vm.state === "paused"
    readonly property bool isLocalHost: App.activeHost.isLocal === true

    ListModel {
        id: termTabsModel
    }

    function vmDisplayIp() {
        if (vm.tailscale_dns && vm.tailscale_dns.length > 0) return vm.tailscale_dns
        if (vm.tailscale_ip && vm.tailscale_ip.length > 0) return vm.tailscale_ip
        if (vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0]
        if (vm.ssh_port && vm.ssh_port > 0) return "127.0.0.1:" + vm.ssh_port
        return "no IP"
    }

    function currentTerm() {
        return termRepeater.itemAt(currentTermIdx)
    }

    function syncDesktopConnection(forceReconnect) {
        if (activeTab === 1 && vm && vm.name && isRunning) {
            if (forceReconnect || connectedDesktopVm !== vm.name || desktopView.backend === "idle") {
                connectedDesktopVm = vm.name
                desktopView.start(App.desktopSpec(vm.name))
            }
            desktopView.forceActiveFocus()
        } else if (connectedDesktopVm.length > 0 && (activeTab !== 1 || !isRunning || !vm || vm.name !== connectedDesktopVm)) {
            connectedDesktopVm = ""
            desktopView.stop()
        }
    }

    onActiveTabChanged: {
        syncDesktopConnection(false)
        if (activeTab === 0) {
            var t = currentTerm()
            if (t) t.forceActiveFocus()
        }
    }

    function refreshActiveVmTabCount() {
        var name = (vm && vm.name) ? vm.name : ""
        var count = 0
        var firstIdx = -1
        for (var i = 0; i < termTabsModel.count; ++i) {
            if (termTabsModel.get(i).vmName === name) {
                if (firstIdx < 0) firstIdx = i
                count++
            }
        }
        activeVmTabCount = count
        if (count === 0) {
            currentTermIdx = -1
        } else if (currentTermIdx < 0 || currentTermIdx >= termTabsModel.count || termTabsModel.get(currentTermIdx).vmName !== name) {
            currentTermIdx = firstIdx
        }
    }

    function addTerminalTab(mode) {
        if (!vm || !vm.name) return
        var id = nextTermTabId++
        var label = mode === "serial" ? ("Serial #" + id) : ("SSH #" + id)
        termTabsModel.append({ tabId: id, label: label, mode: mode, vmName: vm.name })
        currentTermIdx = termTabsModel.count - 1
        refreshActiveVmTabCount()
    }

    function closeTerminalTab(idx) {
        if (idx < 0 || idx >= termTabsModel.count) return
        var item = termRepeater.itemAt(idx)
        if (item) item.stop()
        termTabsModel.remove(idx)
        if (currentTermIdx === idx) {
            currentTermIdx = -1
        } else if (currentTermIdx > idx) {
            currentTermIdx--
        }
        refreshActiveVmTabCount()
    }

    function closeTabsForVm(targetName) {
        for (var i = termTabsModel.count - 1; i >= 0; --i) {
            if (!targetName || termTabsModel.get(i).vmName === targetName) {
                var item = termRepeater.itemAt(i)
                if (item) item.stop()
                termTabsModel.remove(i)
            }
        }
        if (!targetName) {
            autoOpenedVms = ({})
        } else {
            delete autoOpenedVms[targetName]
        }
        if (!targetName || connectedDesktopVm === targetName) {
            connectedDesktopVm = ""
            desktopView.stop()
        }
        currentTermIdx = -1
        refreshActiveVmTabCount()
    }

    function applyStartupTab() {
        if (!vm || !vm.name) return
        if (App.startupTab === "screen") {
            activeTab = 1
            App.consumeStartupTab()
        } else if (App.startupTab === "terminal") {
            activeTab = 0
            App.consumeStartupTab()
        }
    }

    function syncAgentVm() {
        AgentChat.setActiveVm(vm || ({}), App.activeHost || ({}))
    }

    Component.onCompleted: {
        syncAgentVm()
        applyStartupTab()
    }

    Shortcut {
        sequences: ["Ctrl+Shift+A"]
        enabled: root.visible
        onActivated: {
            root.agentDrawerOpen = !root.agentDrawerOpen
            if (root.agentDrawerOpen) {
                agentDrawer.focusInput()
            }
        }
    }

    Connections {
        target: App
        function onSelectedVmChanged() {
            var name = (vm && vm.name) ? vm.name : ""
            var state = (vm && vm.state) ? vm.state : ""
            var runKey = (vm && vm.started_at) ? String(vm.started_at) : ((vm && vm.pid) ? String(vm.pid) : "")
            var sameVm = (name.length > 0 && name === lastVmName)
            var becameRunning = sameVm && state === "running" && lastVmState !== "running"
            var restarted = sameVm && state === "running" && runKey.length > 0 && lastVmInstanceRun.length > 0 && runKey !== lastVmInstanceRun
            lastVmName = name
            lastVmState = state
            lastVmInstanceRun = runKey

            syncAgentVm()
            applyStartupTab()
            refreshActiveVmTabCount()
            if (vm && vm.name && vm.state === "running" && activeVmTabCount === 0 && !autoOpenedVms[vm.name]) {
                autoOpenedVms[vm.name] = true
                addTerminalTab("ssh")
            } else if ((becameRunning || restarted) && activeVmTabCount > 0) {
                var t = currentTerm()
                if (t && !t.running) {
                    t.reconnect()
                }
            }
            syncDesktopConnection(becameRunning || restarted)
        }
        function onStartupOptionsChanged() {
            applyStartupTab()
        }
        function onVmDeleted(name) {
            closeTabsForVm(name)
            AgentChat.clearSessionForVm(name)
        }
        function onHostsChanged() {
            syncAgentVm()
            if (lastHostId !== App.activeHostId) {
                lastHostId = App.activeHostId
                closeTabsForVm("")
            }
        }
    }

    component KeyValue: Item {
        property string label: ""
        property string value: ""

        Layout.fillWidth: true
        implicitHeight: 38

        Text {
            anchors.verticalCenter: parent.verticalCenter
            width: 112
            text: parent.label
            font.family: Theme.uiFont
            font.pixelSize: 12
            color: Theme.muted
            elide: Text.ElideRight
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.left: parent.left
            anchors.leftMargin: 120
            anchors.right: parent.right
            text: parent.value
            font.family: Theme.monoFont
            font.pixelSize: 12
            color: Theme.foreground
            elide: Text.ElideRight
        }

        OmDivider {
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
        }
    }

    component CommandRow: Item {
        id: commandRow

        property string label: ""
        property string command: ""

        Layout.fillWidth: true
        implicitHeight: 42

        RowLayout {
            anchors.fill: parent
            spacing: 8

            Text {
                Layout.preferredWidth: 112
                text: commandRow.label
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }

            Text {
                Layout.fillWidth: true
                text: commandRow.command
                font.family: Theme.monoFont
                font.pixelSize: 12
                color: Theme.foreground
                elide: Text.ElideMiddle
            }

            OmButton {
                text: "Copy"
                variant: "ghost"
                muted: true
                compact: true
                onClicked: App.copyToClipboard(commandRow.command)
            }
        }

        OmDivider {
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
        }
    }

    OmMenu {
        id: termMenu

        OmMenuItem {
            text: "Copy"
            onTriggered: if (root.currentTerm()) root.currentTerm().copySelection()
        }
        OmMenuItem {
            text: "Paste"
            onTriggered: if (root.currentTerm()) root.currentTerm().pasteClipboard()
        }
        OmMenuSeparator {}
        OmMenuItem {
            text: "Reconnect"
            onTriggered: if (root.currentTerm()) root.currentTerm().reconnect()
        }
    }

    ColumnLayout {
        anchors.fill: parent
        spacing: 0

        // Header: identity on the left, Terminal | Desktop switcher in the middle, Stop/Start + overflow menu on the right
        Item {
            Layout.fillWidth: true
            implicitHeight: 48

            RowLayout {
                id: identity
                anchors.left: parent.left
                anchors.leftMargin: 18
                anchors.right: viewTabs.left
                anchors.rightMargin: 16
                anchors.verticalCenter: parent.verticalCenter
                spacing: 10

                OmDot {
                    id: statusDot
                    implicitWidth: 8
                    implicitHeight: 8
                    status: vm.state || "stopped"
                }

                Text {
                    Layout.maximumWidth: 240
                    text: vm.name || ""
                    font.family: Theme.uiFont
                    font.pixelSize: 15
                    font.weight: Font.DemiBold
                    color: Theme.foreground
                    elide: Text.ElideRight
                }

                Text {
                    visible: statusDot.status !== "running"
                    text: statusDot.status
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    font.weight: Font.Medium
                    color: statusDot.tone
                }

                OmBadge {
                    visible: vm.ephemeral === true
                    text: "scratch"
                }

                Text {
                    Layout.fillWidth: true
                    Layout.leftMargin: 2
                    font.family: Theme.monoFont
                    font.pixelSize: 12
                    color: Theme.muted
                    elide: Text.ElideRight
                    text: {
                        var parts = []
                        if (vm.vcpus) parts.push(vm.vcpus + " vCPU")
                        if (vm.memory_mb) {
                            parts.push(vm.memory_mb >= 1024 ? (Math.round(vm.memory_mb / 102.4) / 10) + " GB"
                                                            : vm.memory_mb + " MB")
                        }
                        parts.push(root.vmDisplayIp())
                        return parts.join(" · ")
                    }
                }
            }

            OmSegmentedControl {
                id: viewTabs
                anchors.verticalCenter: parent.verticalCenter
                x: Math.min(Math.max((parent.width - width) / 2, identity.x + identity.implicitWidth + 16),
                            headerActions.x - width - 16)
                compact: true
                model: [
                    { value: 0, label: "Terminal" },
                    { value: 1, label: "Screen" }
                ]
                value: root.activeTab <= 1 ? root.activeTab : -1
                onActivated: function(tab) {
                    root.activeTab = tab
                }
            }

            RowLayout {
                id: headerActions
                anchors.right: parent.right
                anchors.rightMargin: 12
                anchors.verticalCenter: parent.verticalCenter
                spacing: 8

                OmButton {
                    visible: App.recording
                    text: "● Rec"
                    destructive: true
                    compact: true
                    tip: "Stop recording"
                    onClicked: App.toggleRecording(vm.name)
                }

                OmButton {
                    text: "Agent"
                    glyph: "sparkle"
                    variant: root.agentDrawerOpen ? "default" : "ghost"
                    muted: !root.agentDrawerOpen
                    compact: true
                    tip: "Toggle Agent Chat (Ctrl+Shift+A)"
                    onClicked: {
                        root.agentDrawerOpen = !root.agentDrawerOpen
                        if (root.agentDrawerOpen) {
                            agentDrawer.focusInput()
                        }
                    }
                }

                OmButton {
                    text: root.isRunning ? "Stop" : (root.isPaused ? "Resume" : "Start")
                    variant: root.isRunning ? "default" : "primary"
                    compact: true
                    onClicked: {
                        if (root.isRunning) App.stopVm(vm.name, false)
                        else if (root.isPaused) App.resumeVm(vm.name)
                        else App.startVm(vm.name)
                    }
                }

                OmButton {
                    glyph: "more"
                    variant: "ghost"
                    compact: true
                    down: pressed || moreMenu.visible
                    tip: "More actions"
                    onClicked: moreMenu.visible ? moreMenu.close() : moreMenu.open()

                    OmMenu {
                        id: moreMenu
                        x: parent.width - width
                        y: parent.height + 6
                        closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutsideParent

                        OmMenuItem {
                            text: App.snapshots.length > 0 ? ("Snapshots (" + App.snapshots.length + ")") : "Snapshots"
                            onTriggered: {
                                root.activeTab = 2
                                if (vm && vm.name) App.refreshSnapshots(vm.name)
                            }
                        }
                        OmMenuItem {
                            text: "Overview"
                            onTriggered: root.activeTab = 3
                        }
                        OmMenuSeparator {}
                        OmMenuItem {
                            text: "Open in Gliff Window"
                            enabled: root.isRunning
                            onTriggered: App.launchControl(vm.name, false)
                        }
                        OmMenuItem {
                            text: "Restart"
                            enabled: root.isRunning
                            onTriggered: App.restartVm(vm.name)
                        }
                        OmMenuItem {
                            text: root.isPaused ? "Resume" : "Pause"
                            enabled: root.isRunning || root.isPaused
                            onTriggered: root.isPaused ? App.resumeVm(vm.name) : App.pauseVm(vm.name)
                        }
                        OmMenuItem {
                            text: App.recording ? "Stop Recording" : "Record Video"
                            enabled: root.isRunning
                            onTriggered: App.toggleRecording(vm.name)
                        }
                        OmMenuItem {
                            text: "Take Screenshot"
                            enabled: root.isRunning
                            onTriggered: App.takeScreenshot(vm.name)
                        }
                        OmMenuItem {
                            text: "Save as Template…"
                            onTriggered: root.requestSaveAsTemplate(vm.name)
                        }
                        OmMenuSeparator {}
                        OmMenuItem {
                            text: "Delete VM…"
                            destructive: true
                            onTriggered: root.requestDeleteVm(vm.name, root.isRunning || root.isPaused)
                        }
                    }
                }
            }

            OmDivider {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.bottom: parent.bottom
            }
        }

        RowLayout {
            Layout.fillWidth: true
            Layout.fillHeight: true
            spacing: 0

            StackLayout {
                Layout.fillWidth: true
                Layout.fillHeight: true
                currentIndex: root.activeTab

            // TAB 0: Native Embedded Terminal (libghostty-vt + PTY)
            ColumnLayout {
                spacing: 0

                Item {
                    Layout.fillWidth: true
                    implicitHeight: 32

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 10
                        anchors.rightMargin: 10
                        spacing: 2

                        Repeater {
                            model: termTabsModel
                            delegate: Rectangle {
                                required property int index
                                required property string label
                                required property string vmName
                                readonly property bool current: root.currentTermIdx === index

                                visible: vmName === (root.vm.name || "")
                                implicitWidth: termTabRow.implicitWidth + 12
                                implicitHeight: 22
                                radius: 5
                                color: Qt.alpha(Theme.foreground, current ? 0.08 : (tabSelectArea.containsMouse ? 0.04 : 0))

                                MouseArea {
                                    id: tabSelectArea
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    onClicked: {
                                        root.currentTermIdx = index
                                        var t = termRepeater.itemAt(index)
                                        if (t) t.forceActiveFocus()
                                    }
                                }

                                RowLayout {
                                    id: termTabRow
                                    anchors.verticalCenter: parent.verticalCenter
                                    x: 8
                                    spacing: 2

                                    Text {
                                        text: label
                                        font.family: Theme.monoFont
                                        font.pixelSize: 11
                                        color: current ? Theme.foreground : Theme.muted
                                    }

                                    OmIcon {
                                        name: "close"
                                        size: 12
                                        opacity: current || tabSelectArea.containsMouse || closeTabArea.containsMouse ? 1 : 0
                                        color: closeTabArea.containsMouse ? Theme.foreground : Theme.muted

                                        MouseArea {
                                            id: closeTabArea
                                            anchors.fill: parent
                                            hoverEnabled: true
                                            onClicked: root.closeTerminalTab(index)
                                        }
                                    }
                                }
                            }
                        }

                        OmButton {
                            implicitHeight: 22
                            glyph: "plus"
                            variant: "ghost"
                            muted: true
                            tip: "New SSH session"
                            onClicked: root.addTerminalTab("ssh")
                        }

                        Item { Layout.fillWidth: true }

                        OmButton {
                            implicitHeight: 22
                            text: "Serial"
                            variant: "ghost"
                            muted: true
                            compact: true
                            tip: "Open serial console"
                            onClicked: root.addTerminalTab("serial")
                        }

                        OmButton {
                            implicitHeight: 22
                            text: "Reconnect"
                            variant: "ghost"
                            muted: true
                            compact: true
                            enabled: root.activeVmTabCount > 0
                            onClicked: if (root.currentTerm()) root.currentTerm().reconnect()
                        }

                        OmButton {
                            implicitHeight: 22
                            text: "A−"
                            variant: "ghost"
                            muted: true
                            compact: true
                            enabled: root.activeVmTabCount > 0
                            tip: "Smaller text"
                            onClicked: if (root.currentTerm()) root.currentTerm().zoomOut()
                        }

                        OmButton {
                            implicitHeight: 22
                            text: "A+"
                            variant: "ghost"
                            muted: true
                            compact: true
                            enabled: root.activeVmTabCount > 0
                            tip: "Larger text"
                            onClicked: if (root.currentTerm()) root.currentTerm().zoomIn()
                        }
                    }
                }

                Item {
                    Layout.fillWidth: true
                    Layout.fillHeight: true

                    Item {
                        anchors.fill: parent
                        anchors.leftMargin: 10
                        visible: root.activeVmTabCount > 0

                        Repeater {
                            id: termRepeater
                            model: termTabsModel
                            delegate: TerminalView {
                                id: termView
                                required property int index
                                required property string mode
                                required property string vmName

                                anchors.fill: parent
                                visible: index === root.currentTermIdx && vmName === (root.vm.name || "")

                                fontFamily: Theme.monoFont
                                fontSize: 13
                                backgroundColor: Theme.background
                                foregroundColor: Theme.foreground
                                cursorColor: Theme.accent
                                selectionColor: Qt.alpha(Theme.accent, 0.35)
                                ansiPalette: Theme.ansiPalette

                                function reconnect() {
                                    var spec = App.terminalCommand(vmName, mode)
                                    if (spec.error && spec.error.length > 0) {
                                        clear()
                                        writeStatusLine("\x1b[1;33m● " + spec.error + "\x1b[0m")
                                        return
                                    }
                                    start(spec.program, spec.args)
                                    if (root.activeTab === 0 && visible) {
                                        forceActiveFocus()
                                    }
                                }

                                Component.onCompleted: reconnect()
                                onReconnectRequested: reconnect()
                                onSessionExited: function(code) {
                                    writeStatusLine("\r\n\x1b[2m[Session exited with status " + code + " — press Enter or click Reconnect]\x1b[0m")
                                }

                                TapHandler {
                                    acceptedButtons: Qt.RightButton
                                    onTapped: function(point) { termMenu.popup(termView, point.position) }
                                }
                            }
                        }
                    }

                    ColumnLayout {
                        anchors.centerIn: parent
                        spacing: 16
                        visible: root.activeVmTabCount === 0

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            text: vm.state === "running"
                                ? "No terminal session open"
                                : ((vm.name || "") + " is " + (vm.state || "stopped"))
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            color: Theme.muted
                        }

                        RowLayout {
                            Layout.alignment: Qt.AlignHCenter
                            spacing: 8

                            OmButton {
                                visible: !root.isRunning
                                text: "Start Instance"
                                variant: "primary"
                                onClicked: App.startVm(vm.name)
                            }

                            OmButton {
                                text: "Open SSH Terminal"
                                onClicked: root.addTerminalTab("ssh")
                            }

                            OmButton {
                                text: "Serial Console"
                                onClicked: root.addTerminalTab("serial")
                            }
                        }
                    }
                }
            }

            // TAB 1: Embedded Desktop (Gliff over SSH when available, QEMU VNC fallback otherwise)
            ColumnLayout {
                spacing: 0

                Item {
                    Layout.fillWidth: true
                    implicitHeight: 32

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 16
                        anchors.rightMargin: 10
                        spacing: 8

                        OmDot {
                            implicitWidth: 7
                            implicitHeight: 7
                            status: desktopView.backend === "gliff" || desktopView.backend === "vnc"
                                ? "running"
                                : (desktopView.backend === "connecting" ? "starting"
                                   : (desktopView.backend === "error" ? "error" : "stopped"))
                        }

                        Text {
                            text: desktopView.statusText.length > 0
                                ? desktopView.statusText
                                : (root.isRunning ? "Ready to connect" : ((vm.name || "") + " is " + (vm.state || "stopped")))
                            font.family: Theme.monoFont
                            font.pixelSize: 11
                            color: Theme.muted
                            elide: Text.ElideRight
                            Layout.fillWidth: true
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "vnc" && desktopView.gliffAvailable
                            text: "Try Gliff"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.switchBackend("gliff")
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "gliff" && desktopView.vncAvailable
                            text: "QEMU VNC"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.switchBackend("vnc")
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "vnc"
                            text: "Paste"
                            variant: "ghost"
                            muted: true
                            compact: true
                            tip: "Type host clipboard into VM (Ctrl+Shift+V)"
                            onClicked: {
                                desktopView.pasteClipboard()
                                desktopView.forceActiveFocus()
                            }
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning
                            text: "Reconnect"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.reconnect()
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.gliffAvailable
                            text: "Pop Out"
                            variant: "ghost"
                            muted: true
                            compact: true
                            tip: "Open in standalone Gliff window"
                            onClicked: App.launchControl(vm.name, false)
                        }
                    }
                }

                Item {
                    Layout.fillWidth: true
                    Layout.fillHeight: true

                    DesktopView {
                        id: desktopView
                        anchors.fill: parent
                        backgroundColor: Theme.background
                        visible: root.isRunning
                    }

                    // Overlay while connecting, errored, or stopped
                    ColumnLayout {
                        anchors.centerIn: parent
                        spacing: 14
                        visible: !root.isRunning || (!desktopView.hasFrame && desktopView.backend !== "gliff" && desktopView.backend !== "vnc")

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            text: !root.isRunning
                                ? ((vm.name || "") + " is " + (vm.state || "stopped"))
                                : (desktopView.statusText.length > 0 ? desktopView.statusText : "Connecting to screen…")
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            color: desktopView.backend === "error" ? Theme.red : Theme.muted
                        }

                        RowLayout {
                            Layout.alignment: Qt.AlignHCenter
                            spacing: 8

                            OmButton {
                                visible: !root.isRunning
                                text: "Start Instance"
                                variant: "primary"
                                onClicked: App.startVm(vm.name)
                            }

                            OmButton {
                                visible: root.isRunning && desktopView.backend === "error"
                                text: "Retry"
                                variant: "primary"
                                onClicked: desktopView.reconnect()
                            }

                            OmButton {
                                visible: root.isRunning && desktopView.backend === "error" && desktopView.vncAvailable
                                text: "Use QEMU VNC"
                                onClicked: desktopView.switchBackend("vnc")
                            }
                        }
                    }
                }
            }

            // TAB 2: Snapshots (opened from ⋯ menu)
            OmPage {
                OmSectionHeader {
                    title: "Snapshots"
                    description: "Capture disk and RAM state before risky changes, then roll back instantly."

                    OmButton {
                        visible: (App.defaults.snapshot_keep || 0) > 0 && App.snapshots.length > (App.defaults.snapshot_keep || 0)
                        text: "Prune to " + App.defaults.snapshot_keep
                        variant: "ghost"
                        compact: true
                        onClicked: App.pruneSnapshots(vm.name, App.defaults.snapshot_keep)
                    }
                }

                RowLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 12
                    Layout.bottomMargin: 12
                    spacing: 8

                    OmTextField {
                        id: snapNameInput
                        Layout.fillWidth: true
                        placeholderText: "Snapshot name (optional, timestamped if blank)"
                        onAccepted: createSnapshotButton.clicked()
                    }

                    OmCheckBox {
                        id: snapDiskOnlyCheck
                        text: "Disk only"
                        checked: vm.headless === true
                    }

                    OmButton {
                        id: createSnapshotButton
                        text: "Create Snapshot"
                        onClicked: {
                            App.createSnapshot(vm.name, snapNameInput.text, snapDiskOnlyCheck.checked, App.defaults.snapshot_keep || 0)
                            snapNameInput.text = ""
                        }
                    }
                }

                OmDivider { Layout.fillWidth: true }

                Repeater {
                    model: App.snapshots
                    delegate: OmListRow {
                        required property var modelData

                        title: modelData.name || ""
                        monoTitle: true
                        tag: modelData.has_ram ? "RAM + disk" : "disk"
                        detail: {
                            var parts = []
                            if (modelData.created_at) parts.push(String(modelData.created_at).slice(0, 19).replace("T", " "))
                            if (modelData.vm_size) parts.push(modelData.vm_size)
                            return parts.join(" · ")
                        }

                        OmButton {
                            text: "Restore"
                            compact: true
                            onClicked: App.restoreSnapshot(vm.name, modelData.name)
                        }

                        OmButton {
                            text: "Delete"
                            variant: "ghost"
                            destructive: true
                            compact: true
                            onClicked: App.deleteSnapshot(vm.name, modelData.name)
                        }
                    }
                }

                Text {
                    Layout.fillWidth: true
                    Layout.topMargin: 40
                    visible: App.snapshots.length === 0
                    text: "No snapshots yet"
                    horizontalAlignment: Text.AlignHCenter
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    color: Theme.muted
                }
            }

            // TAB 3: Overview (opened from ⋯ menu)
            OmPage {
                OmSectionHeader { title: "Instance" }

                GridLayout {
                    Layout.fillWidth: true
                    columns: 2
                    columnSpacing: 40
                    rowSpacing: 0
                    uniformCellWidths: true

                    KeyValue { label: "Image"; value: vm.image || vm.iso || "Blank disk" }
                    KeyValue { label: "Mode"; value: vm.mode || "tiny" }
                    KeyValue { label: "Compute"; value: (vm.vcpus || 0) + " vCPU · " + (vm.memory_mb || 0) + " MB" }
                    KeyValue {
                        label: "Disk"
                        value: (vm.disk_gb || 0) + " GB" + (vm.disk_actual_bytes ? (" (" + App.formatBytes(vm.disk_actual_bytes) + " used)") : "")
                    }
                    KeyValue { label: "Firmware"; value: vm.uefi ? "UEFI (OVMF)" : "BIOS" }
                    KeyValue { label: "Username"; value: vm.username || "omarchy" }
                    KeyValue { label: "Network"; value: (vm.network_mode || "user") + (vm.ssh_port ? (" · port " + vm.ssh_port) : "") }
                    KeyValue {
                        label: "Isolation"
                        value: {
                            var flags = []
                            if (vm.isolate_network === true) flags.push("isolated network")
                            if (vm.pure_tailscale_ssh === true) flags.push("pure Tailscale SSH")
                            if (vm.tailscale_accept_routes === false) flags.push("no accept routes")
                            return flags.length > 0 ? flags.join(" · ") : "—"
                        }
                    }
                    KeyValue { label: "Tailscale DNS"; value: vm.tailscale_dns || "—" }
                    KeyValue { label: "Tailscale IP"; value: vm.tailscale_ip || "—" }
                }

                OmSectionHeader {
                    Layout.topMargin: 36
                    title: "Access"
                }

                CommandRow {
                    label: "SSH"
                    command: App.sshCommandForVm(vm)
                }

                CommandRow {
                    label: "Remote desktop"
                    command: App.gliffCommandForVm(vm)
                }

                OmSectionHeader {
                    Layout.topMargin: 36
                    visible: cloudInit.visible
                    title: "Cloud-init"
                }

                Rectangle {
                    id: cloudInit
                    Layout.fillWidth: true
                    Layout.topMargin: 12
                    visible: Boolean(vm.cloud_init && vm.cloud_init.length > 0)
                    implicitHeight: cloudInitText.implicitHeight + 24
                    radius: 8
                    color: Qt.alpha(Theme.foreground, 0.04)

                    Text {
                        id: cloudInitText
                        anchors.fill: parent
                        anchors.margins: 12
                        text: vm.cloud_init || ""
                        font.family: Theme.monoFont
                        font.pixelSize: 12
                        color: Theme.foreground
                        wrapMode: Text.WrapAnywhere
                    }
                }
            }
        }

        AgentChatDrawer {
            id: agentDrawer
            visible: root.agentDrawerOpen
            Layout.preferredWidth: 360
            Layout.fillHeight: true
            vmName: root.vm ? (root.vm.name || "") : ""
            onCloseRequested: root.agentDrawerOpen = false
        }
        }
    }
}
