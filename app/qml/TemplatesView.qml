import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

ScrollView {
    id: root
    clip: true
    contentWidth: availableWidth

    signal newVmFromTemplate(string imageName, string imageKind)

    ColumnLayout {
        width: root.width - 48
        x: 24
        y: 24
        spacing: 16

        RowLayout {
            Layout.fillWidth: true

            ColumnLayout {
                spacing: 3
                Layout.fillWidth: true
                Text {
                    text: "Templates & Images"
                    font.family: Theme.uiFont
                    font.pixelSize: 20
                    font.weight: Font.Bold
                    color: Theme.foreground
                }
                Text {
                    text: "Base templates and installer ISOs available on " + (App.activeHost.name || "Local")
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
            }

            OmButton {
                text: "Refresh"
                onClicked: App.refreshAll()
            }
        }

        Rectangle {
            Layout.fillWidth: true
            implicitHeight: Math.max(120, imgListCol.implicitHeight + 20)
            radius: 8
            color: Theme.surface
            border.width: 1
            border.color: Theme.border

            ColumnLayout {
                id: imgListCol
                anchors.fill: parent
                anchors.margins: 10
                spacing: 8

                Repeater {
                    model: App.images
                    delegate: Rectangle {
                        required property var modelData
                        Layout.fillWidth: true
                        height: 62
                        radius: 7
                        color: Theme.surfaceAlt

                        RowLayout {
                            anchors.fill: parent
                            anchors.leftMargin: 14
                            anchors.rightMargin: 14
                            spacing: 12

                            ColumnLayout {
                                Layout.fillWidth: true
                                spacing: 3

                                RowLayout {
                                    spacing: 8
                                    Text {
                                        text: modelData.name || ""
                                        font.family: Theme.uiFont
                                        font.pixelSize: 14
                                        font.weight: Font.DemiBold
                                        color: Theme.foreground
                                    }
                                    OmBadge {
                                        text: (modelData.kind === "iso") ? "ISO" : "TEMPLATE"
                                        tone: (modelData.kind === "iso") ? Theme.yellow : Theme.accent
                                    }
                                    OmBadge {
                                        text: (modelData.format || "qcow2").toUpperCase()
                                        tone: Theme.muted
                                    }
                                }

                                Text {
                                    font.family: Theme.monoFont
                                    font.pixelSize: 11
                                    color: Theme.muted
                                    elide: Text.ElideRight
                                    Layout.fillWidth: true
                                    text: {
                                        var sz = App.formatBytes(modelData.size_bytes || 0)
                                        var vsz = modelData.virtual_size ? (" · " + App.formatBytes(modelData.virtual_size) + " virtual") : ""
                                        var desc = modelData.description ? (" · " + modelData.description) : ""
                                        return sz + vsz + desc
                                    }
                                }
                            }

                            OmButton {
                                text: "New VM"
                                variant: "primary"
                                compact: true
                                onClicked: root.newVmFromTemplate(modelData.name, modelData.kind || "base")
                            }

                            OmButton {
                                text: "Delete"
                                variant: "danger"
                                compact: true
                                onClicked: App.deleteImage(modelData.name)
                            }
                        }
                    }
                }

                Text {
                    visible: App.images.length === 0
                    Layout.alignment: Qt.AlignHCenter
                    Layout.topMargin: 28
                    Layout.bottomMargin: 28
                    text: "No templates or ISOs found on this host.\nImport one via CLI (omamox image pull omarchy-cloud) or save any VM as a template."
                    horizontalAlignment: Text.AlignHCenter
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    color: Theme.muted
                }
            }
        }
    }
}
