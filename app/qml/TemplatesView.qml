import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal newVmFromTemplate(string imageName, string imageKind)

    component ImageSection: ColumnLayout {
        id: section

        property string title: ""
        property var images: []
        signal newVm(var image)

        Layout.fillWidth: true
        Layout.topMargin: 32
        visible: images.length > 0
        spacing: 0

        OmSectionHeader { title: section.title }

        Repeater {
            model: section.images
            delegate: OmListRow {
                required property var modelData

                title: modelData.name || ""
                detail: {
                    var parts = [App.formatBytes(modelData.size_bytes || 0)]
                    if (modelData.virtual_size && modelData.virtual_size !== modelData.size_bytes) {
                        parts.push(App.formatBytes(modelData.virtual_size) + " virtual")
                    }
                    if (modelData.kind !== "iso") parts.push(modelData.format || "qcow2")
                    if (modelData.description) parts.push(modelData.description)
                    return parts.join(" · ")
                }

                OmButton {
                    text: "New VM"
                    compact: true
                    onClicked: section.newVm(modelData)
                }

                OmButton {
                    text: "Delete"
                    variant: "ghost"
                    destructive: true
                    compact: true
                    onClicked: App.deleteImage(modelData.name)
                }
            }
        }
    }

    RowLayout {
        Layout.fillWidth: true
        spacing: 16

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 4

            Text {
                Layout.fillWidth: true
                text: "Templates"
                font.family: Theme.uiFont
                font.pixelSize: 20
                font.weight: Font.DemiBold
                color: Theme.foreground
            }

            Text {
                Layout.fillWidth: true
                text: "Base templates and installer ISOs on " + (App.activeHost.name || "Local")
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.muted
                elide: Text.ElideRight
            }
        }

        OmButton {
            text: "Refresh"
            glyph: "refresh"
            onClicked: App.refreshAll()
        }
    }

    ImageSection {
        title: "Base Templates"
        images: App.baseTemplates
        onNewVm: function(image) { root.newVmFromTemplate(image.name, image.kind || "base") }
    }

    ImageSection {
        title: "Installer ISOs"
        images: App.installerIsos
        onNewVm: function(image) { root.newVmFromTemplate(image.name, "iso") }
    }

    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 32
        visible: App.images.length === 0
        spacing: 12

        OmDivider { Layout.fillWidth: true }

        Text {
            Layout.fillWidth: true
            Layout.topMargin: 36
            text: "No templates or ISOs on this host"
            horizontalAlignment: Text.AlignHCenter
            font.family: Theme.uiFont
            font.pixelSize: 14
            color: Theme.foreground
        }

        Text {
            Layout.fillWidth: true
            text: "Import one with omamox image pull omarchy-cloud, or save any VM as a template."
            horizontalAlignment: Text.AlignHCenter
            wrapMode: Text.WordWrap
            font.family: Theme.uiFont
            font.pixelSize: 13
            color: Theme.muted
        }
    }
}
