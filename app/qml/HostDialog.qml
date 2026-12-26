import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

Dialog {
    id: dlg

    modal: true
    anchors.centerIn: parent
    width: Math.min(460, parent ? parent.width - 48 : 460)
    padding: 0
    closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutside

    property string editHostId: ""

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

    background: Rectangle {
        radius: 10
        color: Theme.surface
        border.width: 1
        border.color: Theme.borderStrong
    }

    contentItem: ColumnLayout {
        spacing: 0

        ColumnLayout {
            Layout.fillWidth: true
            Layout.margins: 18
            spacing: 12

            Text {
                text: dlg.editHostId.length > 0 ? "Edit Remote Hypervisor" : "Add Remote Hypervisor"
                font.family: Theme.uiFont
                font.pixelSize: 16
                font.weight: Font.Bold
                color: Theme.foreground
            }

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 4
                Text {
                    text: "Display Name"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
                OmTextField {
                    id: hostNameField
                    Layout.fillWidth: true
                    placeholderText: "e.g. DevHost NUC"
                }
            }

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 4
                Text {
                    text: "Hypervisor URL (HTTPS / Tailscale)"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
                OmTextField {
                    id: hostUrlField
                    Layout.fillWidth: true
                    monospace: true
                    placeholderText: "https://devhost.tail32f559.ts.net"
                }
            }

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 4
                Text {
                    text: "API Bearer Token (optional if behind Tailscale Serve auth)"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
                OmTextField {
                    id: hostTokenField
                    Layout.fillWidth: true
                    monospace: true
                    echoMode: TextInput.Password
                    placeholderText: "Paste api.token or leave blank"
                }
            }

            OmCheckBox {
                id: tsSshCheck
                text: "Use 'tailscale ssh' instead of OpenSSH for terminals"
            }

            RowLayout {
                Layout.fillWidth: true
                Layout.topMargin: 6
                spacing: 8

                Item { Layout.fillWidth: true }

                OmButton {
                    text: "Cancel"
                    onClicked: dlg.close()
                }

                OmButton {
                    text: dlg.editHostId.length > 0 ? "Save Host" : "Add Host"
                    variant: "primary"
                    enabled: hostUrlField.text.trim().length > 0
                    onClicked: {
                        if (dlg.editHostId.length > 0) {
                            App.updateHost(dlg.editHostId, hostNameField.text, hostUrlField.text, hostTokenField.text, tsSshCheck.checked)
                        } else {
                            App.addHost(hostNameField.text, hostUrlField.text, hostTokenField.text, tsSshCheck.checked)
                        }
                        dlg.close()
                    }
                }
            }
        }
    }
}
