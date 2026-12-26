import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

ScrollView {
    id: root
    clip: true
    contentWidth: availableWidth

    signal openAddHost()
    signal openEditHost(var hostData)

    property bool defaultsDirty: false
    property bool syncingDefaults: false
    property string lastHostId: App.activeHostId

    function syncDefaultsFromApp() {
        syncingDefaults = true
        isoCheck.checked = App.defaults.isolate_network === true
        pureTsCheck.checked = App.defaults.pure_tailscale_ssh === true
        acceptRoutesCheck.checked = App.defaults.tailscale_accept_routes !== false
        defaultCloudInitArea.text = App.defaults.default_cloud_init || ""
        defaultsDirty = false
        syncingDefaults = false
    }

    Component.onCompleted: syncDefaultsFromApp()

    Connections {
        target: App
        function onDefaultsChanged() {
            if (!root.defaultsDirty) {
                syncDefaultsFromApp()
            }
        }
        function onHostsChanged() {
            if (root.lastHostId !== App.activeHostId) {
                root.lastHostId = App.activeHostId
                syncDefaultsFromApp()
            }
        }
    }

    ColumnLayout {
        width: root.width - 48
        x: 24
        y: 24
        spacing: 18

        Text {
            text: "Settings & Hypervisor Defaults"
            font.family: Theme.uiFont
            font.pixelSize: 20
            font.weight: Font.Bold
            color: Theme.foreground
        }

        // Card 1: Multi-Host Hypervisors
        Rectangle {
            Layout.fillWidth: true
            implicitHeight: hostsCardCol.implicitHeight + 28
            radius: 8
            color: Theme.surface
            border.width: 1
            border.color: Theme.border

            ColumnLayout {
                id: hostsCardCol
                anchors.fill: parent
                anchors.margins: 14
                spacing: 10

                RowLayout {
                    Layout.fillWidth: true

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 2
                        Text {
                            text: "Hypervisor Hosts"
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                        }
                        Text {
                            text: "Saved in ~/.config/omamox/hosts.json (mode 0600). Switch between local and remote Tailscale hypervisors."
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.muted
                        }
                    }

                    OmButton {
                        text: "+ Add Remote Host"
                        variant: "primary"
                        compact: true
                        onClicked: root.openAddHost()
                    }
                }

                Repeater {
                    model: App.hosts
                    delegate: Rectangle {
                        required property var modelData
                        Layout.fillWidth: true
                        height: 54
                        radius: 7
                        color: Theme.surfaceAlt
                        border.width: modelData.id === App.activeHostId ? 1 : 0
                        border.color: Theme.accent

                        RowLayout {
                            anchors.fill: parent
                            anchors.leftMargin: 12
                            anchors.rightMargin: 12
                            spacing: 10

                            ColumnLayout {
                                Layout.fillWidth: true
                                spacing: 2

                                RowLayout {
                                    spacing: 8
                                    Text {
                                        text: modelData.name
                                        font.family: Theme.uiFont
                                        font.pixelSize: 13
                                        font.weight: Font.DemiBold
                                        color: Theme.foreground
                                    }
                                    OmBadge {
                                        visible: modelData.id === App.activeHostId
                                        text: "ACTIVE"
                                        tone: Theme.green
                                    }
                                    OmBadge {
                                        text: modelData.isLocal ? "LOCAL SOCKET" : "REMOTE HTTPS"
                                        tone: Theme.blue
                                    }
                                    OmBadge {
                                        visible: !modelData.isLocal && modelData.useTailscaleSsh === true
                                        text: "TAILSCALE SSH"
                                        tone: Theme.accent
                                    }
                                }

                                Text {
                                    text: modelData.isLocal
                                        ? "Auto-discovered ($XDG_RUNTIME_DIR/omamox/omamoxd.sock)"
                                        : (modelData.url + (modelData.hasToken ? " · Bearer token saved" : " · Tailscale Serve auth"))
                                    font.family: Theme.monoFont
                                    font.pixelSize: 11
                                    color: Theme.muted
                                    elide: Text.ElideRight
                                    Layout.fillWidth: true
                                }
                            }

                            OmButton {
                                visible: modelData.id !== App.activeHostId
                                text: "Connect"
                                compact: true
                                onClicked: App.selectHost(modelData.id)
                            }

                            OmButton {
                                visible: !modelData.isLocal
                                text: "Edit"
                                compact: true
                                onClicked: root.openEditHost(modelData)
                            }

                            OmButton {
                                visible: !modelData.isLocal
                                text: "Remove"
                                compact: true
                                variant: "danger"
                                onClicked: App.removeHost(modelData.id)
                            }
                        }
                    }
                }
            }
        }

        // Card 2: Selected Host Defaults (GET/PUT /api/v1/defaults)
        Rectangle {
            Layout.fillWidth: true
            implicitHeight: defaultsCol.implicitHeight + 28
            radius: 8
            color: Theme.surface
            border.width: 1
            border.color: Theme.border

            ColumnLayout {
                id: defaultsCol
                anchors.fill: parent
                anchors.margins: 14
                spacing: 10

                RowLayout {
                    Layout.fillWidth: true

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 2
                        Text {
                            text: "Hypervisor Defaults (" + (App.activeHost.name || "Local") + ")"
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                        }
                        Text {
                            text: App.defaultsSupported
                                ? "Applied by default to every new VM launched on this hypervisor."
                                : "This daemon does not expose /api/v1/defaults yet."
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.muted
                        }
                    }

                    OmButton {
                        text: "Save Defaults"
                        variant: "primary"
                        compact: true
                        enabled: App.connected && App.defaultsSupported
                        onClicked: {
                            root.defaultsDirty = false
                            App.saveDefaults({
                                isolate_network: isoCheck.checked,
                                pure_tailscale_ssh: pureTsCheck.checked,
                                tailscale_accept_routes: acceptRoutesCheck.checked,
                                default_cloud_init: defaultCloudInitArea.text
                            })
                        }
                    }
                }

                OmCheckBox {
                    id: isoCheck
                    text: "Isolate guest network from host LAN / loopback (DevBox isolation)"
                    enabled: App.defaultsSupported
                    onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
                }

                OmCheckBox {
                    id: pureTsCheck
                    text: "Pure Tailscale SSH (disable sshd & local port forwarding)"
                    enabled: App.defaultsSupported
                    onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
                }

                OmCheckBox {
                    id: acceptRoutesCheck
                    text: "Accept Tailscale subnet routes inside new VMs (--accept-routes)"
                    enabled: App.defaultsSupported
                    onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
                }

                Text {
                    text: "Default Cloud-init / Setup Script (#cloud-config or #!/bin/bash)"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                    Layout.topMargin: 4
                }

                Rectangle {
                    Layout.fillWidth: true
                    height: 150
                    radius: 6
                    color: Theme.background
                    border.width: 1
                    border.color: defaultCloudInitArea.activeFocus ? Theme.accent : Theme.border

                    ScrollView {
                        anchors.fill: parent
                        anchors.margins: 4
                        clip: true

                        TextArea {
                            id: defaultCloudInitArea
                            enabled: App.defaultsSupported
                            font.family: Theme.monoFont
                            font.pixelSize: 12
                            color: Theme.foreground
                            placeholderTextColor: Theme.muted
                            placeholderText: "#cloud-config\npackages:\n  - ripgrep\n  - fd"
                            selectByMouse: true
                            background: null
                            onTextChanged: if (!root.syncingDefaults) root.defaultsDirty = true
                        }
                    }
                }
            }
        }

        // Card 3: Warm Standby Pool
        Rectangle {
            Layout.fillWidth: true
            implicitHeight: poolCol.implicitHeight + 28
            radius: 8
            color: Theme.surface
            border.width: 1
            border.color: Theme.border

            ColumnLayout {
                id: poolCol
                anchors.fill: parent
                anchors.margins: 14
                spacing: 10

                RowLayout {
                    Layout.fillWidth: true
                    spacing: 10

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 2
                        Text {
                            text: "Warm Standby Pool"
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                        }
                        Text {
                            text: "Keep a pre-booted Tiny VM paused in memory for sub-second launches."
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.muted
                        }
                    }

                    OmBadge {
                        text: (App.pool.target || 0) > 0
                            ? ((App.pool.ready || 0) + "/" + (App.pool.target || 0) + " READY")
                            : "DISABLED"
                        tone: (App.pool.ready || 0) > 0 ? Theme.green : Theme.muted
                    }

                    OmButton {
                        text: (App.pool.target || 0) > 0 ? "Disable Standby" : "Keep 1 Warm"
                        compact: true
                        enabled: App.connected
                        onClicked: {
                            var img = App.pool.image || (App.baseTemplates.length > 0 ? App.baseTemplates[0].name : "")
                            App.setPoolTarget((App.pool.target || 0) > 0 ? 0 : 1, img)
                        }
                    }
                }
            }
        }
    }
}
