import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

Dialog {
    id: dlg

    modal: true
    anchors.centerIn: parent
    width: Math.min(440, parent ? parent.width - 48 : 440)
    padding: 0
    closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutside

    property string sourceVmName: ""

    function openForVm(vmName) {
        sourceVmName = vmName
        tplNameField.text = vmName + "-template"
        tplDescField.text = ""
        open()
        tplNameField.forceActiveFocus()
        tplNameField.selectAll()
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
                text: "Save " + dlg.sourceVmName + " as Template"
                font.family: Theme.uiFont
                font.pixelSize: 16
                font.weight: Font.Bold
                color: Theme.foreground
            }

            Text {
                Layout.fillWidth: true
                wrapMode: Text.WordWrap
                text: "Seals the VM disk into a reusable copy-on-write base template. Running VMs will be prepped and shut down cleanly first."
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 4
                Text {
                    text: "Template Name"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
                OmTextField {
                    id: tplNameField
                    Layout.fillWidth: true
                    placeholderText: "e.g. team-devbox"
                }
            }

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 4
                Text {
                    text: "Description (optional)"
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
                OmTextField {
                    id: tplDescField
                    Layout.fillWidth: true
                    placeholderText: "Omarchy Cloud + dev tools"
                }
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
                    text: "Save Template"
                    variant: "primary"
                    enabled: tplNameField.text.trim().length > 0
                    onClicked: {
                        App.sealVm(dlg.sourceVmName, tplNameField.text, tplDescField.text)
                        dlg.close()
                    }
                }
            }
        }
    }
}
