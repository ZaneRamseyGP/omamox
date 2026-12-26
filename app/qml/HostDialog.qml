import QtQuick
import QtQuick.Layouts

OmDialog {
    id: dlg

    property string editHostId: ""
    readonly property bool valid: hostUrlField.text.trim().length > 0

    function openAdd() {
        editHostId = ""
        hostNameField.text = ""
        hostUrlField.text = ""
        hostTokenField.text = ""
        tsSshCheck.checked = false
        open()
        hostNameField.forceActiveFocus()
    }

    function openEdit(hostData) {
        editHostId = hostData.id || ""
        hostNameField.text = hostData.name || ""
        hostUrlField.text = hostData.url || ""
        hostTokenField.text = hostData.token || ""
        tsSshCheck.checked = hostData.useTailscaleSsh === true
        open()
        hostNameField.forceActiveFocus()
    }

    width: Math.min(460, parent ? parent.width - 48 : 460)
    title: editHostId.length > 0 ? "Edit Remote Hypervisor" : "Add Remote Hypervisor"

    onAccepted: {
        if (editHostId.length > 0) {
            App.updateHost(editHostId, hostNameField.text, hostUrlField.text, hostTokenField.text, tsSshCheck.checked)
        } else {
            App.addHost(hostNameField.text, hostUrlField.text, hostTokenField.text, tsSshCheck.checked)
        }
    }

    contentItem: ColumnLayout {
        spacing: 14

        OmField {
            label: "Display name"

            OmTextField {
                id: hostNameField
                Layout.fillWidth: true
                placeholderText: "e.g. DevHost NUC"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }

        OmField {
            label: "Hypervisor URL (HTTPS or Tailscale)"

            OmTextField {
                id: hostUrlField
                Layout.fillWidth: true
                monospace: true
                placeholderText: "https://devhost.tail32f559.ts.net"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }

        OmField {
            label: "API bearer token (optional behind Tailscale Serve auth)"

            OmTextField {
                id: hostTokenField
                Layout.fillWidth: true
                monospace: true
                echoMode: TextInput.Password
                placeholderText: "Paste api.token or leave blank"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }

        OmCheckBox {
            id: tsSshCheck
            text: "Use tailscale ssh instead of OpenSSH for terminals"
        }
    }

    actions: [
        OmButton {
            text: "Cancel"
            onClicked: dlg.reject()
        },
        OmButton {
            text: dlg.editHostId.length > 0 ? "Save Host" : "Add Host"
            variant: "primary"
            enabled: dlg.valid
            onClicked: dlg.accept()
        }
    ]
}
