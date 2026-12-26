import QtQuick
import QtQuick.Layouts

// Section heading: title, optional description, trailing actions (children), and a hairline underneath.
ColumnLayout {
    id: header

    property string title: ""
    property string description: ""
    default property alias actions: actionRow.data

    Layout.fillWidth: true
    spacing: 12

    RowLayout {
        Layout.fillWidth: true
        spacing: 16

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 3

            Text {
                Layout.fillWidth: true
                text: header.title
                font.family: Theme.uiFont
                font.pixelSize: 14
                font.weight: Font.DemiBold
                color: Theme.foreground
                elide: Text.ElideRight
            }

            Text {
                Layout.fillWidth: true
                visible: header.description.length > 0
                text: header.description
                font.family: Theme.uiFont
                font.pixelSize: 12
                lineHeight: 1.25
                color: Theme.muted
                wrapMode: Text.WordWrap
            }
        }

        RowLayout {
            id: actionRow
            spacing: 10
        }
    }

    OmDivider { Layout.fillWidth: true }
}
