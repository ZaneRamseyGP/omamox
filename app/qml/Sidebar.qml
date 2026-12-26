import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

Rectangle {
    id: sidebar

    property string currentSection: "vm" // "vm" | "templates" | "settings"
    signal openNewVm()
    signal openAddHost()
    signal sectionSelected(string section)

    color: Theme.surface
    border.width: 0

    // Right hairline border
    Rectangle {
        anchors.top: parent.top
        anchors.bottom: parent.bottom
        anchors.right: parent.right
        width: 1
        color: Theme.border
    }

    function stateColor(st) {
        if (st === "running") return Theme.green
        if (st === "starting" || st === "paused" || st === "stopping") return Theme.yellow
        if (st === "error") return Theme.red
        return Theme.muted
    }

    function vmAddressHint(vm) {
        if (vm.tailscale_dns && vm.tailscale_dns.length > 0) return vm.tailscale_dns
        if (vm.tailscale_ip && vm.tailscale_ip.length > 0) return vm.tailscale_ip
        if (vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0]
        if (vm.ssh_port && vm.ssh_port > 0) return "127.0.0.1:" + vm.ssh_port
        return vm.preset || vm.mode || ""
    }

    ColumnLayout {
        anchors.fill: parent
        anchors.margins: 12
        spacing: 10

        // Host switcher card
        Rectangle {
            Layout.fillWidth: true
            implicitHeight: hostCol.implicitHeight + 18
            radius: 8
            color: Theme.surfaceAlt
            border.width: 1
            border.color: Theme.border

            ColumnLayout {
                id: hostCol
                anchors.fill: parent
                anchors.margins: 9
                spacing: 6

                RowLayout {
                    Layout.fillWidth: true
                    spacing: 6

                    Rectangle {
                        width: 8
                        height: 8
                        radius: 4
                        color: App.connected ? Theme.green : Theme.red
                    }

                    ComboBox {
                        id: hostCombo
                        Layout.fillWidth: true
                        implicitHeight: 28
                        model: App.hosts
                        textRole: "name"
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

                        contentItem: Text {
                            leftPadding: 4
                            rightPadding: 20
                            text: hostCombo.displayText
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                            verticalAlignment: Text.AlignVCenter
                            elide: Text.ElideRight
                        }

                        background: Rectangle {
                            radius: 5
                            color: hostCombo.hovered ? Theme.surfaceHover : "transparent"
                        }

                        popup: Popup {
                            y: hostCombo.height + 4
                            width: hostCombo.width + 28
                            padding: 4
                            background: Rectangle {
                                radius: 7
                                color: Theme.surface
                                border.width: 1
                                border.color: Theme.borderStrong
                            }
                            contentItem: ListView {
                                clip: true
                                implicitHeight: contentHeight
                                model: hostCombo.popup.visible ? hostCombo.delegateModel : null
                            }
                        }

                        delegate: ItemDelegate {
                            required property var modelData
                            required property int index
                            width: hostCombo.width + 20
                            height: 32
                            highlighted: hostCombo.highlightedIndex === index
                            contentItem: RowLayout {
                                spacing: 6
                                Text {
                                    text: modelData.name
                                    font.family: Theme.uiFont
                                    font.pixelSize: 13
                                    color: Theme.foreground
                                    Layout.fillWidth: true
                                    elide: Text.ElideRight
                                }
                                Text {
                                    text: modelData.isLocal ? "local" : "remote"
                                    font.family: Theme.monoFont
                                    font.pixelSize: 10
                                    color: Theme.muted
                                }
                            }
                            background: Rectangle {
                                radius: 5
                                color: parent.hovered ? Theme.surfaceHover : "transparent"
                            }
                        }
                    }

                    OmButton {
                        text: "+"
                        compact: true
                        variant: "ghost"
                        implicitWidth: 26
                        ToolTip.visible: hovered
                        ToolTip.text: "Add Remote Hypervisor"
                        onClicked: sidebar.openAddHost()
                    }
                }

                // Live host metrics summary
                Text {
                    Layout.fillWidth: true
                    font.family: Theme.monoFont
                    font.pixelSize: 11
                    color: App.connected ? Theme.muted : Theme.red
                    elide: Text.ElideRight
                    text: {
                        if (!App.connected) {
                            return App.connectionError.length > 0 ? App.connectionError : "Disconnected"
                        }
                        var hi = App.hostInfo
                        var cpu = hi.cpu_cores ? (hi.cpu_cores + "C") : "—"
                        var memUsed = hi.mem_used_bytes ? App.formatBytes(hi.mem_used_bytes) : "—"
                        var memTot = hi.mem_total_bytes ? App.formatBytes(hi.mem_total_bytes) : "—"
                        var diskFree = hi.disk_free_bytes ? (App.formatBytes(hi.disk_free_bytes) + " free") : ""
                        return cpu + " · " + memUsed + "/" + memTot + (diskFree ? " · " + diskFree : "")
                    }
                }

                RowLayout {
                    Layout.fillWidth: true
                    spacing: 6
                    visible: App.connected

                    Text {
                        font.family: Theme.uiFont
                        font.pixelSize: 11
                        color: Theme.muted
                        text: {
                            var running = App.hostInfo.running_vms || 0
                            var total = App.vms.length
                            return running + " running · " + total + (total === 1 ? " VM" : " VMs")
                        }
                        Layout.fillWidth: true
                    }

                    Rectangle {
                        visible: (App.pool.target || 0) > 0
                        implicitWidth: warmLabel.implicitWidth + 10
                        implicitHeight: 18
                        radius: 9
                        color: Qt.rgba(Theme.green.r, Theme.green.g, Theme.green.b, 0.14)
                        Text {
                            id: warmLabel
                            anchors.centerIn: parent
                            font.family: Theme.uiFont
                            font.pixelSize: 10
                            font.weight: Font.DemiBold
                            color: Theme.green
                            text: (App.pool.ready || 0) > 0
                                  ? ("● " + App.pool.ready + " Warm")
                                  : "◌ Warming"
                        }
                    }
                }
            }
        }

        // Primary + New button
        OmButton {
            Layout.fillWidth: true
            text: "+ New VM"
            variant: "primary"
            enabled: App.connected
            onClicked: sidebar.openNewVm()
        }

        // Section label
        RowLayout {
            Layout.fillWidth: true
            Layout.topMargin: 2

            Text {
                text: "INSTANCES"
                font.family: Theme.uiFont
                font.pixelSize: 11
                font.weight: Font.DemiBold
                font.letterSpacing: 0.7
                color: Theme.muted
                Layout.fillWidth: true
            }

            Text {
                text: App.vms.length
                font.family: Theme.monoFont
                font.pixelSize: 11
                color: Theme.muted
            }
        }

        // VM List
        ListView {
            id: vmList
            Layout.fillWidth: true
            Layout.fillHeight: true
            clip: true
            spacing: 4
            model: App.vms

            delegate: Rectangle {
                required property var modelData
                width: vmList.width
                height: 54
                radius: 7

                readonly property bool isSelected: sidebar.currentSection === "vm" && App.selectedVmName === modelData.name

                color: isSelected
                    ? Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.14)
                    : (vmRowMouse.containsMouse ? Theme.surfaceHover : "transparent")
                border.width: isSelected ? 1 : 0
                border.color: Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.35)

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
                    anchors.leftMargin: 10
                    anchors.rightMargin: 10
                    spacing: 9

                    Rectangle {
                        width: 8
                        height: 8
                        radius: 4
                        color: sidebar.stateColor(modelData.state)
                    }

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 2

                        RowLayout {
                            Layout.fillWidth: true
                            spacing: 6

                            Text {
                                text: modelData.name
                                font.family: Theme.uiFont
                                font.pixelSize: 13
                                font.weight: isSelected ? Font.DemiBold : Font.Medium
                                color: Theme.foreground
                                elide: Text.ElideRight
                                Layout.fillWidth: true
                            }

                            Text {
                                text: (modelData.preset || modelData.mode || "").toLowerCase()
                                font.family: Theme.monoFont
                                font.pixelSize: 10
                                color: Theme.muted
                            }
                        }

                        Text {
                            text: sidebar.vmAddressHint(modelData)
                            font.family: Theme.monoFont
                            font.pixelSize: 11
                            color: Theme.muted
                            elide: Text.ElideRight
                            Layout.fillWidth: true
                        }
                    }
                }
            }

            Text {
                anchors.centerIn: parent
                visible: App.vms.length === 0
                width: parent.width - 20
                wrapMode: Text.WordWrap
                horizontalAlignment: Text.AlignHCenter
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
                text: App.connected ? "No VMs yet.\nClick + New VM to launch one." : "Connect to a host daemon\nto view VMs."
            }
        }

        Rectangle {
            Layout.fillWidth: true
            height: 1
            color: Theme.border
        }

        // Bottom navigation: Templates, Settings, Refresh
        ColumnLayout {
            Layout.fillWidth: true
            spacing: 4

            Rectangle {
                Layout.fillWidth: true
                height: 34
                radius: 6
                color: sidebar.currentSection === "templates"
                    ? Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.14)
                    : (tplMouse.containsMouse ? Theme.surfaceHover : "transparent")

                MouseArea {
                    id: tplMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    cursorShape: Qt.PointingHandCursor
                    onClicked: sidebar.sectionSelected("templates")
                }

                RowLayout {
                    anchors.fill: parent
                    anchors.leftMargin: 10
                    anchors.rightMargin: 10
                    Text {
                        text: "Templates"
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        font.weight: sidebar.currentSection === "templates" ? Font.DemiBold : Font.Normal
                        color: sidebar.currentSection === "templates" ? Theme.accent : Theme.foreground
                        Layout.fillWidth: true
                    }
                    Text {
                        text: App.images.length
                        font.family: Theme.monoFont
                        font.pixelSize: 11
                        color: Theme.muted
                    }
                }
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 4

                Rectangle {
                    Layout.fillWidth: true
                    height: 34
                    radius: 6
                    color: sidebar.currentSection === "settings"
                        ? Qt.rgba(Theme.accent.r, Theme.accent.g, Theme.accent.b, 0.14)
                        : (cfgMouse.containsMouse ? Theme.surfaceHover : "transparent")

                    MouseArea {
                        id: cfgMouse
                        anchors.fill: parent
                        hoverEnabled: true
                        cursorShape: Qt.PointingHandCursor
                        onClicked: sidebar.sectionSelected("settings")
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        anchors.left: parent.left
                        anchors.leftMargin: 10
                        text: "Settings & Defaults"
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        font.weight: sidebar.currentSection === "settings" ? Font.DemiBold : Font.Normal
                        color: sidebar.currentSection === "settings" ? Theme.accent : Theme.foreground
                    }
                }

                OmButton {
                    text: "↻"
                    compact: true
                    variant: "ghost"
                    implicitWidth: 32
                    ToolTip.visible: hovered
                    ToolTip.text: "Refresh"
                    onClicked: App.refreshAll()
                }
            }
        }
    }
}
