import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import Omamox 1.0

Item {
    id: root

    property var vm: App.selectedVm
    property int activeTab: 0 // 0=Terminal, 1=Snapshots, 2=Overview
    property int nextTermTabId: 1
    property int currentTermIdx: -1
    property int activeVmTabCount: 0
    property var autoOpenedVms: ({})
    property string lastHostId: App.activeHostId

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

    function statusTone(st) {
        if (st === "running") return Theme.green
        if (st === "starting" || st === "paused" || st === "stopping") return Theme.yellow
        if (st === "error") return Theme.red
        return Theme.muted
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
        currentTermIdx = -1
        refreshActiveVmTabCount()
    }

    Connections {
        target: App
        function onSelectedVmChanged() {
            refreshActiveVmTabCount()
            if (vm && vm.name && vm.state === "running" && activeVmTabCount === 0 && !autoOpenedVms[vm.name]) {
                autoOpenedVms[vm.name] = true
                addTerminalTab("ssh")
            }
        }
        function onVmDeleted(name) {
            closeTabsForVm(name)
        }
        function onHostsChanged() {
            if (lastHostId !== App.activeHostId) {
                lastHostId = App.activeHostId
                closeTabsForVm("")
            }
        }
    }

    ColumnLayout {
        anchors.fill: parent
        spacing: 0

        // Header bar
        Rectangle {
            Layout.fillWidth: true
            implicitHeight: headerLayout.implicitHeight + 24
            color: Theme.surface

            Rectangle {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.bottom: parent.bottom
                height: 1
                color: Theme.border
            }

            ColumnLayout {
                id: headerLayout
                anchors.fill: parent
                anchors.margins: 12
                anchors.leftMargin: 18
                anchors.rightMargin: 18
                spacing: 10

                // Top row: Name + status + primary actions
                RowLayout {
                    Layout.fillWidth: true
                    spacing: 10

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 4

                        RowLayout {
                            spacing: 8

                            Text {
                                text: vm.name || ""
                                font.family: Theme.uiFont
                                font.pixelSize: 18
                                font.weight: Font.Bold
                                color: Theme.foreground
                            }

                            OmBadge {
                                text: (vm.state || "stopped").toUpperCase()
                                tone: root.statusTone(vm.state)
                            }

                            OmBadge {
                                text: (vm.mode || "tiny").toUpperCase()
                                tone: Theme.blue
                            }

                            OmBadge {
                                visible: vm.ephemeral === true
                                text: "SCRATCH"
                                tone: Theme.yellow
                            }
                        }

                        Text {
                            font.family: Theme.monoFont
                            font.pixelSize: 12
                            color: Theme.muted
                            elide: Text.ElideRight
                            Layout.fillWidth: true
                            text: {
                                var vcpu = (vm.vcpus || 0) + " vCPU"
                                var ram = vm.memory_mb ? ((vm.memory_mb >= 1024 ? (vm.memory_mb / 1024) + " GB" : vm.memory_mb + " MB") + " RAM") : ""
                                var disk = (vm.disk_gb || 0) + " GB disk"
                                var rss = vm.mem_rss_bytes ? (" · " + App.formatBytes(vm.mem_rss_bytes) + " RSS") : ""
                                return vcpu + " · " + ram + " · " + disk + " · " + root.vmDisplayIp() + rss
                            }
                        }
                    }

                    // Primary Control (Gliff) button
                    OmButton {
                        text: "Control"
                        variant: "primary"
                        enabled: root.isRunning
                        ToolTip.visible: hovered
                        ToolTip.text: "Open remote desktop with Gliff"
                        onClicked: App.launchControl(vm.name, false)
                    }

                    OmButton {
                        text: root.isRunning ? "Stop" : (root.isPaused ? "Resume" : "Start")
                        onClicked: {
                            if (root.isRunning) App.stopVm(vm.name, false)
                            else if (root.isPaused) App.resumeVm(vm.name)
                            else App.startVm(vm.name)
                        }
                    }

                    OmButton {
                        text: "Restart"
                        enabled: root.isRunning
                        onClicked: App.restartVm(vm.name)
                    }

                    OmButton {
                        text: root.isPaused ? "Resume" : "Pause"
                        enabled: root.isRunning || root.isPaused
                        onClicked: root.isPaused ? App.resumeVm(vm.name) : App.pauseVm(vm.name)
                    }

                    OmButton {
                        text: App.recording ? "● Stop Rec" : "Record"
                        variant: App.recording ? "danger" : "default"
                        enabled: root.isRunning
                        ToolTip.visible: hovered
                        ToolTip.text: App.recording ? "Stop VM video recording" : "Record VM screen video"
                        onClicked: App.toggleRecording(vm.name)
                    }

                    OmButton {
                        text: "Screenshot"
                        enabled: root.isRunning
                        ToolTip.visible: hovered
                        ToolTip.text: "Save VM screenshot to Pictures"
                        onClicked: App.takeScreenshot(vm.name)
                    }

                    OmButton {
                        text: "Save as Template"
                        onClicked: root.requestSaveAsTemplate(vm.name)
                    }

                    OmButton {
                        text: "Delete"
                        variant: "danger"
                        onClicked: root.requestDeleteVm(vm.name, root.isRunning || root.isPaused)
                    }
                }

                // Sub-tabs: Terminal | Snapshots | Overview & Config
                RowLayout {
                    spacing: 4

                    Repeater {
                        model: ["Terminal", "Snapshots", "Overview & Config"]
                        delegate: Rectangle {
                            required property string modelData
                            required property int index
                            implicitWidth: tabLabel.implicitWidth + 24
                            implicitHeight: 30
                            radius: 6
                            color: root.activeTab === index
                                ? Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.16)
                                : (tabHover.containsMouse ? Theme.surfaceHover : "transparent")

                            Text {
                                id: tabLabel
                                anchors.centerIn: parent
                                text: index === 1 && App.snapshots.length > 0
                                    ? (modelData + " (" + App.snapshots.length + ")")
                                    : modelData
                                font.family: Theme.uiFont
                                font.pixelSize: 13
                                font.weight: root.activeTab === index ? Font.DemiBold : Font.Normal
                                color: root.activeTab === index ? Theme.accent : Theme.muted
                            }

                            MouseArea {
                                id: tabHover
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: {
                                    root.activeTab = index
                                    if (index === 1 && vm && vm.name) {
                                        App.refreshSnapshots(vm.name)
                                    }
                                }
                            }
                        }
                    }

                    Item { Layout.fillWidth: true }
                }
            }
        }

        // Tab content area
        StackLayout {
            Layout.fillWidth: true
            Layout.fillHeight: true
            currentIndex: root.activeTab

            // TAB 0: Native Embedded Terminal (libghostty-vt + PTY)
            ColumnLayout {
                spacing: 0

                // Slim terminal toolbar
                Rectangle {
                    Layout.fillWidth: true
                    height: 36
                    color: Theme.surfaceAlt

                    Rectangle {
                        anchors.left: parent.left
                        anchors.right: parent.right
                        anchors.bottom: parent.bottom
                        height: 1
                        color: Theme.border
                    }

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 12
                        anchors.rightMargin: 12
                        spacing: 6

                        Repeater {
                            model: termTabsModel
                            delegate: Rectangle {
                                required property int index
                                required property string label
                                required property string vmName
                                visible: vmName === (root.vm.name || "")
                                implicitWidth: termTabRow.implicitWidth + 14
                                implicitHeight: 24
                                radius: 5
                                color: root.currentTermIdx === index
                                    ? Theme.surface
                                    : (tabSelectArea.containsMouse ? Theme.surfaceHover : "transparent")
                                border.width: root.currentTermIdx === index ? 1 : 0
                                border.color: Theme.border

                                MouseArea {
                                    id: tabSelectArea
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: {
                                        root.currentTermIdx = index
                                        var t = termRepeater.itemAt(index)
                                        if (t) t.forceActiveFocus()
                                    }
                                }

                                RowLayout {
                                    id: termTabRow
                                    anchors.centerIn: parent
                                    spacing: 6

                                    Text {
                                        text: label
                                        font.family: Theme.monoFont
                                        font.pixelSize: 11
                                        color: root.currentTermIdx === index ? Theme.foreground : Theme.muted
                                    }

                                    Item {
                                        implicitWidth: 16
                                        implicitHeight: 16

                                        Text {
                                            anchors.centerIn: parent
                                            text: "×"
                                            font.pixelSize: 12
                                            color: closeTabArea.containsMouse ? Theme.foreground : Theme.muted
                                        }

                                        MouseArea {
                                            id: closeTabArea
                                            anchors.fill: parent
                                            hoverEnabled: true
                                            cursorShape: Qt.PointingHandCursor
                                            onClicked: root.closeTerminalTab(index)
                                        }
                                    }
                                }
                            }
                        }

                        OmButton {
                            text: "+ SSH"
                            compact: true
                            variant: "ghost"
                            onClicked: root.addTerminalTab("ssh")
                        }

                        OmButton {
                            visible: root.isLocalHost
                            text: "+ Serial"
                            compact: true
                            variant: "ghost"
                            ToolTip.visible: hovered
                            ToolTip.text: "Open local serial rescue console"
                            onClicked: root.addTerminalTab("serial")
                        }

                        Item { Layout.fillWidth: true }

                        OmButton {
                            text: "Reconnect"
                            compact: true
                            variant: "ghost"
                            enabled: root.activeVmTabCount > 0
                            onClicked: {
                                var item = termRepeater.itemAt(root.currentTermIdx)
                                if (item) item.reconnect()
                            }
                        }

                        OmButton {
                            text: "A-"
                            compact: true
                            variant: "ghost"
                            enabled: root.activeVmTabCount > 0
                            onClicked: {
                                var item = termRepeater.itemAt(root.currentTermIdx)
                                if (item) item.zoomOut()
                            }
                        }

                        OmButton {
                            text: "A+"
                            compact: true
                            variant: "ghost"
                            enabled: root.activeVmTabCount > 0
                            onClicked: {
                                var item = termRepeater.itemAt(root.currentTermIdx)
                                if (item) item.zoomIn()
                            }
                        }

                        OmButton {
                            text: "Copy"
                            compact: true
                            variant: "ghost"
                            enabled: root.activeVmTabCount > 0
                            onClicked: {
                                var item = termRepeater.itemAt(root.currentTermIdx)
                                if (item) item.copySelection()
                            }
                        }

                        OmButton {
                            text: "Paste"
                            compact: true
                            variant: "ghost"
                            enabled: root.activeVmTabCount > 0
                            onClicked: {
                                var item = termRepeater.itemAt(root.currentTermIdx)
                                if (item) item.pasteClipboard()
                            }
                        }
                    }
                }

                // Terminal container
                Rectangle {
                    Layout.fillWidth: true
                    Layout.fillHeight: true
                    color: Theme.background

                    Item {
                        anchors.fill: parent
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
                                selectionColor: Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.35)
                                ansiPalette: Theme.ansiPalette

                                function reconnect() {
                                    var spec = App.terminalCommand(vmName, mode)
                                    if (spec.error && spec.error.length > 0) {
                                        clear()
                                        writeStatusLine("\x1b[1;33m● " + spec.error + "\x1b[0m")
                                        return
                                    }
                                    start(spec.program, spec.args)
                                    forceActiveFocus()
                                }

                                Component.onCompleted: reconnect()
                                onSessionExited: function(code) {
                                    writeStatusLine("\r\n\x1b[2m[Session exited with status " + code + " — click Reconnect to restart]\x1b[0m")
                                }
                            }
                        }
                    }

                    // Empty state when VM is stopped/starting or no tabs open
                    ColumnLayout {
                        anchors.centerIn: parent
                        spacing: 10
                        visible: root.activeVmTabCount === 0

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            text: vm.state === "running"
                                ? "No terminal tab open"
                                : ("Instance " + (vm.name || "") + " is " + (vm.state || "stopped"))
                            font.family: Theme.uiFont
                            font.pixelSize: 15
                            font.weight: Font.Medium
                            color: Theme.foreground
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
                                variant: root.isRunning ? "primary" : "default"
                                onClicked: root.addTerminalTab("ssh")
                            }

                            OmButton {
                                visible: root.isLocalHost
                                text: "Serial Console"
                                onClicked: root.addTerminalTab("serial")
                            }
                        }
                    }
                }
            }

            // TAB 1: Snapshots
            ScrollView {
                clip: true
                contentWidth: availableWidth

                ColumnLayout {
                    width: parent.width - 40
                    x: 20
                    y: 20
                    spacing: 14

                    Rectangle {
                        Layout.fillWidth: true
                        implicitHeight: snapCreateRow.implicitHeight + 24
                        radius: 8
                        color: Theme.surface
                        border.width: 1
                        border.color: Theme.border

                        RowLayout {
                            id: snapCreateRow
                            anchors.fill: parent
                            anchors.margins: 12
                            spacing: 10

                            OmTextField {
                                id: snapNameInput
                                Layout.fillWidth: true
                                placeholderText: "Snapshot name (optional, auto-timestamped if blank)"
                                onAccepted: {
                                    App.createSnapshot(vm.name, snapNameInput.text)
                                    snapNameInput.text = ""
                                }
                            }

                            OmButton {
                                text: "Create Snapshot"
                                variant: "primary"
                                onClicked: {
                                    App.createSnapshot(vm.name, snapNameInput.text)
                                    snapNameInput.text = ""
                                }
                            }
                        }
                    }

                    Rectangle {
                        Layout.fillWidth: true
                        implicitHeight: Math.max(96, snapListCol.implicitHeight + 20)
                        radius: 8
                        color: Theme.surface
                        border.width: 1
                        border.color: Theme.border

                        ColumnLayout {
                            id: snapListCol
                            anchors.fill: parent
                            anchors.margins: 10
                            spacing: 6

                            Repeater {
                                model: App.snapshots
                                delegate: Rectangle {
                                    required property var modelData
                                    Layout.fillWidth: true
                                    height: 46
                                    radius: 6
                                    color: Theme.surfaceAlt

                                    RowLayout {
                                        anchors.fill: parent
                                        anchors.leftMargin: 12
                                        anchors.rightMargin: 12
                                        spacing: 10

                                        Text {
                                            text: modelData.name || ""
                                            font.family: Theme.monoFont
                                            font.pixelSize: 13
                                            font.weight: Font.Medium
                                            color: Theme.foreground
                                        }

                                        OmBadge {
                                            text: modelData.has_ram ? "RAM + DISK" : "DISK"
                                            tone: modelData.has_ram ? Theme.green : Theme.blue
                                        }

                                        Text {
                                            text: modelData.vm_size || ""
                                            font.family: Theme.monoFont
                                            font.pixelSize: 11
                                            color: Theme.muted
                                        }

                                        Item { Layout.fillWidth: true }

                                        Text {
                                            text: modelData.created_at ? String(modelData.created_at).slice(0, 19).replace("T", " ") : ""
                                            font.family: Theme.monoFont
                                            font.pixelSize: 11
                                            color: Theme.muted
                                        }

                                        OmButton {
                                            text: "Restore"
                                            compact: true
                                            onClicked: App.restoreSnapshot(vm.name, modelData.name)
                                        }

                                        OmButton {
                                            text: "Delete"
                                            compact: true
                                            variant: "danger"
                                            onClicked: App.deleteSnapshot(vm.name, modelData.name)
                                        }
                                    }
                                }
                            }

                            Text {
                                visible: App.snapshots.length === 0
                                Layout.alignment: Qt.AlignHCenter
                                Layout.topMargin: 20
                                Layout.bottomMargin: 20
                                text: "No snapshots yet. Capture a snapshot before risky changes to roll back instantaneously."
                                font.family: Theme.uiFont
                                font.pixelSize: 13
                                color: Theme.muted
                            }
                        }
                    }
                }
            }

            // TAB 2: Overview & Config
            ScrollView {
                clip: true
                contentWidth: availableWidth

                ColumnLayout {
                    width: parent.width - 40
                    x: 20
                    y: 20
                    spacing: 14

                    // Specs + Security/Isolation badges
                    Rectangle {
                        Layout.fillWidth: true
                        implicitHeight: specCol.implicitHeight + 28
                        radius: 8
                        color: Theme.surface
                        border.width: 1
                        border.color: Theme.border

                        ColumnLayout {
                            id: specCol
                            anchors.fill: parent
                            anchors.margins: 14
                            spacing: 12

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 8

                                Text {
                                    text: "Instance Overview"
                                    font.family: Theme.uiFont
                                    font.pixelSize: 14
                                    font.weight: Font.DemiBold
                                    color: Theme.foreground
                                    Layout.fillWidth: true
                                }

                                OmBadge {
                                    visible: vm.isolate_network === true
                                    text: "ISOLATED NETWORK"
                                    tone: Theme.green
                                }

                                OmBadge {
                                    visible: vm.pure_tailscale_ssh === true
                                    text: "PURE TAILSCALE SSH"
                                    tone: Theme.accent
                                }

                                OmBadge {
                                    visible: vm.tailscale_accept_routes === false
                                    text: "NO ACCEPT ROUTES"
                                    tone: Theme.yellow
                                }
                            }

                            GridLayout {
                                Layout.fillWidth: true
                                columns: 4
                                columnSpacing: 16
                                rowSpacing: 10

                                Repeater {
                                    model: [
                                        { k: "Template / Image", v: vm.image || vm.iso || "Blank disk" },
                                        { k: "Compute", v: (vm.vcpus || 0) + " vCPU · " + (vm.memory_mb || 0) + " MB" },
                                        { k: "Disk", v: (vm.disk_gb || 0) + " GB" + (vm.disk_actual_bytes ? (" (" + App.formatBytes(vm.disk_actual_bytes) + " used)") : "") },
                                        { k: "Firmware", v: vm.uefi ? "UEFI (OVMF)" : "BIOS" },
                                        { k: "Username", v: vm.username || "omarchy" },
                                        { k: "Tailscale DNS", v: vm.tailscale_dns || "—" },
                                        { k: "Tailscale IP", v: vm.tailscale_ip || "—" },
                                        { k: "Network / SSH", v: (vm.network_mode || "user") + (vm.ssh_port ? (" · port " + vm.ssh_port) : "") }
                                    ]
                                    delegate: ColumnLayout {
                                        required property var modelData
                                        spacing: 2
                                        Text {
                                            text: modelData.k
                                            font.family: Theme.uiFont
                                            font.pixelSize: 11
                                            color: Theme.muted
                                        }
                                        Text {
                                            text: modelData.v
                                            font.family: Theme.monoFont
                                            font.pixelSize: 12
                                            color: Theme.foreground
                                            elide: Text.ElideRight
                                            Layout.fillWidth: true
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // Quick Copy SSH & Control commands
                    Rectangle {
                        Layout.fillWidth: true
                        implicitHeight: cmdCol.implicitHeight + 28
                        radius: 8
                        color: Theme.surface
                        border.width: 1
                        border.color: Theme.border

                        ColumnLayout {
                            id: cmdCol
                            anchors.fill: parent
                            anchors.margins: 14
                            spacing: 10

                            Text {
                                text: "Quick Access Commands"
                                font.family: Theme.uiFont
                                font.pixelSize: 14
                                font.weight: Font.DemiBold
                                color: Theme.foreground
                            }

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 8

                                Rectangle {
                                    Layout.fillWidth: true
                                    height: 34
                                    radius: 6
                                    color: Theme.background
                                    border.width: 1
                                    border.color: Theme.border

                                    Text {
                                        anchors.verticalCenter: parent.verticalCenter
                                        anchors.left: parent.left
                                        anchors.right: parent.right
                                        anchors.margins: 10
                                        text: App.sshCommandForVm(vm)
                                        font.family: Theme.monoFont
                                        font.pixelSize: 12
                                        color: Theme.foreground
                                        elide: Text.ElideRight
                                    }
                                }

                                OmButton {
                                    text: "Copy SSH"
                                    onClicked: App.copyToClipboard(App.sshCommandForVm(vm))
                                }
                            }

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 8

                                Rectangle {
                                    Layout.fillWidth: true
                                    height: 34
                                    radius: 6
                                    color: Theme.background
                                    border.width: 1
                                    border.color: Theme.border

                                    Text {
                                        anchors.verticalCenter: parent.verticalCenter
                                        anchors.left: parent.left
                                        anchors.right: parent.right
                                        anchors.margins: 10
                                        text: App.gliffCommandForVm(vm)
                                        font.family: Theme.monoFont
                                        font.pixelSize: 12
                                        color: Theme.foreground
                                        elide: Text.ElideRight
                                    }
                                }

                                OmButton {
                                    text: "Copy Control"
                                    onClicked: App.copyToClipboard(App.gliffCommandForVm(vm))
                                }
                            }
                        }
                    }

                    // Cloud-init script preview if attached
                    Rectangle {
                        visible: Boolean(vm.cloud_init && vm.cloud_init.length > 0)
                        Layout.fillWidth: true
                        implicitHeight: ciCol.implicitHeight + 28
                        radius: 8
                        color: Theme.surface
                        border.width: 1
                        border.color: Theme.border

                        ColumnLayout {
                            id: ciCol
                            anchors.fill: parent
                            anchors.margins: 14
                            spacing: 8

                            Text {
                                text: "Cloud-init / Setup Script"
                                font.family: Theme.uiFont
                                font.pixelSize: 14
                                font.weight: Font.DemiBold
                                color: Theme.foreground
                            }

                            Rectangle {
                                Layout.fillWidth: true
                                implicitHeight: Math.min(220, ciText.implicitHeight + 20)
                                radius: 6
                                color: Theme.background
                                border.width: 1
                                border.color: Theme.border

                                Text {
                                    id: ciText
                                    anchors.fill: parent
                                    anchors.margins: 10
                                    text: vm.cloud_init || ""
                                    font.family: Theme.monoFont
                                    font.pixelSize: 12
                                    color: Theme.foreground
                                    wrapMode: Text.WrapAnywhere
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}
