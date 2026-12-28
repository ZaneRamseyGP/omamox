import QtQuick
import QtQuick.Layouts

Rectangle {
    id: sidebar

    property string currentSection: "vm" // "vm" | "templates" | "settings"
    signal openNewVm()
    signal openAddHost()
    signal sectionSelected(string section)

    color: Theme.surface

    readonly property int poolTarget: App.pool.target || 0
    readonly property int poolReady: App.pool.ready || 0
    readonly property int poolWarming: App.pool.warming || 0
    readonly property string poolError: App.pool.last_error || ""
    readonly property color poolTone: poolReady > 0
        ? Theme.green
        : (poolWarming > 0 ? Theme.yellow : (poolTarget > 0 && poolError.length > 0 ? Theme.red : Theme.muted))

    function resolvePoolImage() {
        var cur = App.pool.image || ""
        var bases = App.baseTemplates || []
        for (var i = 0; i < bases.length; ++i) {
            if (bases[i].name === cur) return cur
        }
        return bases.length > 0 ? bases[0].name : cur
    }

    function warmStandbyStatus() {
        if (poolReady > 0) return poolTarget > 1 ? (poolReady + "/" + poolTarget + " ready") : "ready"
        if (poolWarming > 0) return "warming…"
        if (poolTarget > 0 && poolError.length > 0) return "error"
        if (poolTarget > 0) return "on"
        return "off"
    }

    function warmStandbyTip() {
        if (poolTarget > 0 && poolError.length > 0) return "Warm standby error: " + poolError + " — click to turn off"
        if (poolReady > 0) return poolReady + " pre-booted Tiny VM ready for instant launch — click to turn off"
        if (poolWarming > 0) return "Pre-booting a Tiny VM in the background — click to turn off"
        if (App.baseTemplates.length === 0) return "Pull a base template first to enable Warm Standby"
        return "Keep 1 pre-booted Tiny VM paused in RAM for instant launches"
    }

    function toggleWarmStandby() {
        if (!App.connected) return
        if (poolTarget > 0) {
            App.setPoolTarget(0, resolvePoolImage())
        } else if (App.baseTemplates.length === 0) {
            sidebar.sectionSelected("templates")
        } else {
            App.setPoolTarget(1, resolvePoolImage())
        }
    }

    function vmAddressHint(vm) {
        if (vm.tailscale_dns && vm.tailscale_dns.length > 0) return vm.tailscale_dns
        if (vm.tailscale_ip && vm.tailscale_ip.length > 0) return vm.tailscale_ip
        if (vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0]
        if (vm.ssh_port && vm.ssh_port > 0) return "127.0.0.1:" + vm.ssh_port
        return vm.state || ""
    }

    // "32C · 40/60 GB · 746 GB free"
    function hostTelemetry() {
        if (!App.connected) {
            return App.connectionError.length > 0 ? App.connectionError : "Disconnected"
        }
        var info = App.hostInfo
        var parts = []
        if (info.cpu_cores) parts.push(info.cpu_cores + "C")
        if (info.mem_total_bytes) {
            var total = App.formatBytes(info.mem_total_bytes)
            var used = App.formatBytes(info.mem_used_bytes || 0)
            var unit = total.slice(total.lastIndexOf(" "))
            parts.push((used.endsWith(unit) ? used.slice(0, -unit.length) : used) + "/" + total)
        }
        if (info.disk_free_bytes) parts.push(App.formatBytes(info.disk_free_bytes) + " free")
        return parts.length > 0 ? parts.join(" · ") : "Connected"
    }

    component NavRow: Rectangle {
        id: nav

        property string label: ""
        property string count: ""
        property bool current: false
        signal clicked()

        Layout.fillWidth: true
        implicitHeight: 30
        radius: 6
        color: current ? Qt.alpha(Theme.accent, 0.13)
                       : Qt.alpha(Theme.foreground, navMouse.containsMouse ? 0.05 : 0)

        Behavior on color { ColorAnimation { duration: 100 } }

        MouseArea {
            id: navMouse
            anchors.fill: parent
            hoverEnabled: true
            cursorShape: Qt.PointingHandCursor
            onClicked: nav.clicked()
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.left: parent.left
            anchors.leftMargin: 10
            text: nav.label
            font.family: Theme.uiFont
            font.pixelSize: 13
            font.weight: nav.current ? Font.Medium : Font.Normal
            color: nav.current || navMouse.containsMouse ? Theme.foreground : Qt.alpha(Theme.foreground, 0.75)
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.right: parent.right
            anchors.rightMargin: 10
            text: nav.count
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: Theme.muted
        }
    }

    ColumnLayout {
        anchors.fill: parent
        anchors.rightMargin: 1
        spacing: 0

        // Host row: its hairline continues the main header's across the window
        RowLayout {
            Layout.fillWidth: true
            Layout.preferredHeight: 47
            Layout.leftMargin: 14
            Layout.rightMargin: 8
            spacing: 2

            OmDot {
                implicitWidth: 8
                implicitHeight: 8
                tone: App.connected ? Theme.green : Theme.red
            }

            OmComboBox {
                id: hostCombo
                Layout.fillWidth: true
                flat: true
                model: App.hosts
                textRole: "name"
                detailFor: function(host) { return host.isLocal ? "local" : "remote" }
                currentIndex: {
                    for (var i = 0; i < App.hosts.length; ++i) {
                        if (App.hosts[i].id === App.activeHostId) return i
                    }
                    return 0
                }
                onActivated: function(idx) {
                    if (idx >= 0 && idx < App.hosts.length) {
                        App.selectHost(App.hosts[idx].id)
                    }
                }
            }

            OmButton {
                glyph: "refresh"
                variant: "ghost"
                muted: true
                compact: true
                tip: "Refresh"
                onClicked: App.refreshAll()
            }

            OmButton {
                glyph: "plus"
                variant: "ghost"
                muted: true
                compact: true
                tip: "Add remote hypervisor"
                onClicked: sidebar.openAddHost()
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Telemetry whisper, level with the terminal session strip
        Text {
            Layout.fillWidth: true
            Layout.preferredHeight: 32
            Layout.leftMargin: 18
            Layout.rightMargin: 12
            text: sidebar.hostTelemetry()
            verticalAlignment: Text.AlignVCenter
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: App.connected ? Theme.muted : Theme.red
            elide: Text.ElideRight
        }

        // Instances
        RowLayout {
            Layout.fillWidth: true
            Layout.leftMargin: 18
            Layout.rightMargin: 8
            Layout.topMargin: 8
            Layout.bottomMargin: 4
            spacing: 6

            Text {
                text: "INSTANCES"
                font.family: Theme.uiFont
                font.pixelSize: 11
                font.weight: Font.DemiBold
                font.letterSpacing: 0.6
                color: Theme.muted
            }

            Text {
                Layout.fillWidth: true
                visible: App.vms.length > 0
                text: App.vms.length
                font.family: Theme.monoFont
                font.pixelSize: 11
                color: Qt.alpha(Theme.foreground, 0.3)
            }

            Item {
                Layout.fillWidth: true
                visible: App.vms.length === 0
            }

            OmButton {
                text: "New"
                glyph: "plus"
                variant: "ghost"
                muted: true
                compact: true
                spacing: 3
                enabled: App.connected
                tip: "New virtual machine"
                onClicked: sidebar.openNewVm()
            }
        }

        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            ListView {
                id: vmList
                anchors.fill: parent
                anchors.leftMargin: 8
                anchors.rightMargin: 8
                clip: true
                spacing: 2
                model: App.vms

                delegate: Rectangle {
                    required property var modelData
                    readonly property bool isSelected: sidebar.currentSection === "vm" && App.selectedVmName === modelData.name

                    width: vmList.width
                    height: 46
                    radius: 6
                    color: isSelected ? Qt.alpha(Theme.accent, 0.13)
                                      : Qt.alpha(Theme.foreground, vmRowMouse.containsMouse ? 0.05 : 0)

                    Behavior on color { ColorAnimation { duration: 100 } }

                    MouseArea {
                        id: vmRowMouse
                        anchors.fill: parent
                        hoverEnabled: true
                        cursorShape: Qt.PointingHandCursor
                        onClicked: {
                            App.selectVm(modelData.name)
                            sidebar.sectionSelected("vm")
                        }
                    }

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 11
                        anchors.rightMargin: 10
                        spacing: 10

                        OmDot { status: modelData.state || "stopped" }

                        ColumnLayout {
                            Layout.fillWidth: true
                            spacing: 2

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 6

                                Text {
                                    Layout.fillWidth: true
                                    text: modelData.name
                                    font.family: Theme.uiFont
                                    font.pixelSize: 13
                                    font.weight: Font.Medium
                                    color: Theme.foreground
                                    elide: Text.ElideRight
                                }

                                Text {
                                    text: (modelData.preset || modelData.mode || "").toLowerCase()
                                    font.family: Theme.monoFont
                                    font.pixelSize: 10
                                    color: Theme.muted
                                }
                            }

                            Text {
                                Layout.fillWidth: true
                                text: sidebar.vmAddressHint(modelData)
                                font.family: Theme.monoFont
                                font.pixelSize: 11
                                color: Theme.muted
                                elide: Text.ElideRight
                            }
                        }
                    }
                }
            }

            Text {
                anchors.centerIn: parent
                width: parent.width - 40
                visible: App.vms.length === 0
                text: App.connected ? "No instances yet" : "Not connected to a host"
                horizontalAlignment: Text.AlignHCenter
                wrapMode: Text.WordWrap
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Navigation & Warm Standby
        ColumnLayout {
            Layout.fillWidth: true
            Layout.margins: 8
            spacing: 2

            // Quiet 1-click Warm Standby indicator/toggle
            Rectangle {
                id: warmRow
                visible: App.connected
                Layout.fillWidth: true
                implicitHeight: 30
                radius: 6
                color: Qt.alpha(Theme.foreground, warmMouse.containsMouse ? 0.05 : 0)

                Behavior on color { ColorAnimation { duration: 100 } }

                MouseArea {
                    id: warmMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    cursorShape: Qt.PointingHandCursor
                    onClicked: sidebar.toggleWarmStandby()
                }

                OmToolTip {
                    parent: warmRow
                    visible: warmMouse.containsMouse
                    text: sidebar.warmStandbyTip()
                }

                RowLayout {
                    anchors.fill: parent
                    anchors.leftMargin: 10
                    anchors.rightMargin: 10
                    spacing: 8

                    OmDot {
                        implicitWidth: 6
                        implicitHeight: 6
                        tone: sidebar.poolTarget > 0 || sidebar.poolReady > 0 || sidebar.poolWarming > 0
                            ? sidebar.poolTone
                            : Qt.alpha(Theme.foreground, 0.28)

                        SequentialAnimation on opacity {
                            running: sidebar.poolWarming > 0
                            loops: Animation.Infinite
                            NumberAnimation { from: 1.0; to: 0.25; duration: 600; easing.type: Easing.InOutSine }
                            NumberAnimation { from: 0.25; to: 1.0; duration: 600; easing.type: Easing.InOutSine }
                        }
                    }

                    Text {
                        Layout.fillWidth: true
                        text: "Warm standby"
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        color: sidebar.poolTarget > 0 || warmMouse.containsMouse
                            ? Theme.foreground
                            : Qt.alpha(Theme.foreground, 0.75)
                        elide: Text.ElideRight
                    }

                    Text {
                        text: sidebar.warmStandbyStatus()
                        font.family: Theme.monoFont
                        font.pixelSize: 11
                        color: sidebar.poolTone
                    }
                }
            }

            NavRow {
                label: "Templates"
                count: App.images.length > 0 ? App.images.length : ""
                current: sidebar.currentSection === "templates"
                onClicked: sidebar.sectionSelected("templates")
            }

            NavRow {
                label: "Settings"
                current: sidebar.currentSection === "settings"
                onClicked: sidebar.sectionSelected("settings")
            }
        }
    }

    Rectangle {
        anchors.top: parent.top
        anchors.bottom: parent.bottom
        anchors.right: parent.right
        width: 1
        color: Theme.border
    }
}
