import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal openAddHost()
    signal openEditHost(var hostData)

    property bool defaultsDirty: false
    property bool syncingDefaults: false
    property string lastHostId: App.activeHostId
    readonly property int poolTarget: App.pool.target || 0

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

    Text {
        Layout.fillWidth: true
        text: "Settings"
        font.family: Theme.uiFont
        font.pixelSize: 20
        font.weight: Font.DemiBold
        color: Theme.foreground
    }

    // Hypervisor hosts
    OmSectionHeader {
        Layout.topMargin: 32
        title: "Hypervisors"
        description: "Local and remote Tailscale hosts, saved in ~/.config/omamox/hosts.json (mode 0600)."

        OmButton {
            text: "Add Host"
            glyph: "plus"
            compact: true
            onClicked: root.openAddHost()
        }
    }

    Repeater {
        model: App.hosts
        delegate: OmListRow {
            required property var modelData
            readonly property bool active: modelData.id === App.activeHostId

            title: modelData.name
            tag: active ? "Active" : ""
            tagTone: Theme.green
            detail: modelData.isLocal
                ? "Local socket · $XDG_RUNTIME_DIR/omamox/omamoxd.sock"
                : (modelData.url
                   + (modelData.hasToken ? " · bearer token" : " · Tailscale Serve auth")
                   + (modelData.useTailscaleSsh === true ? " · tailscale ssh" : ""))

            OmButton {
                visible: !active
                text: "Connect"
                compact: true
                onClicked: App.selectHost(modelData.id)
            }

            OmButton {
                visible: !modelData.isLocal
                text: "Edit"
                variant: "ghost"
                compact: true
                onClicked: root.openEditHost(modelData)
            }

            OmButton {
                visible: !modelData.isLocal
                text: "Remove"
                variant: "ghost"
                destructive: true
                compact: true
                onClicked: App.removeHost(modelData.id)
            }
        }
    }

    // Selected host defaults (GET/PUT /api/v1/defaults)
    OmSectionHeader {
        Layout.topMargin: 40
        title: "New VM Defaults on " + (App.activeHost.name || "Local")
        description: App.defaultsSupported
            ? "Applied to every new VM launched on this hypervisor."
            : "This daemon does not expose /api/v1/defaults yet."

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

    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 10
        spacing: 2

        OmCheckBox {
            id: isoCheck
            text: "Isolate guest network from host LAN and loopback"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: pureTsCheck
            text: "Pure Tailscale SSH (disable sshd and local port forwarding)"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: acceptRoutesCheck
            text: "Accept Tailscale subnet routes inside new VMs"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }
    }

    OmField {
        Layout.topMargin: 14
        label: "Default cloud-init or setup script"

        OmTextArea {
            id: defaultCloudInitArea
            Layout.fillWidth: true
            minimumHeight: 130
            enabled: App.defaultsSupported
            placeholderText: "#cloud-config\npackages:\n  - ripgrep\n  - fd"
            onTextChanged: if (!root.syncingDefaults) root.defaultsDirty = true
        }
    }

    // Warm standby pool
    OmSectionHeader {
        Layout.topMargin: 40
        title: "Warm Standby"
        description: "Keep a pre-booted Tiny VM paused in memory for sub-second launches."

        Text {
            text: root.poolTarget > 0 ? ((App.pool.ready || 0) + " of " + root.poolTarget + " ready") : "Off"
            font.family: Theme.uiFont
            font.pixelSize: 12
            color: (App.pool.ready || 0) > 0 ? Theme.green : Theme.muted
        }

        OmButton {
            text: root.poolTarget > 0 ? "Turn Off" : "Keep 1 Warm"
            compact: true
            enabled: App.connected
            onClicked: {
                var img = App.pool.image || (App.baseTemplates.length > 0 ? App.baseTemplates[0].name : "")
                App.setPoolTarget(root.poolTarget > 0 ? 0 : 1, img)
            }
        }
    }
}
