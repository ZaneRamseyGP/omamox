import QtQuick
import QtQuick.Layouts

// Hairline-divided list row: a title with an optional quiet tag, a mono detail line, and trailing actions (children).
Item {
    id: row

    property string title: ""
    property bool monoTitle: false
    property string tag: ""
    property color tagTone: Theme.muted
    property string detail: ""
    default property alias actions: actionRow.data

    Layout.fillWidth: true
    implicitHeight: 58

    RowLayout {
        anchors.fill: parent
        spacing: 16

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 4

            RowLayout {
                Layout.fillWidth: true
                spacing: 8

                Text {
                    Layout.fillWidth: true
                    Layout.maximumWidth: Math.ceil(implicitWidth)
                    text: row.title
                    font.family: row.monoTitle ? Theme.monoFont : Theme.uiFont
                    font.pixelSize: 13
                    font.weight: Font.Medium
                    color: Theme.foreground
                    elide: Text.ElideRight
                }

                OmBadge {
                    visible: row.tag.length > 0
                    text: row.tag
                    tone: row.tagTone
                }

                Item { Layout.fillWidth: true }
            }

            Text {
                Layout.fillWidth: true
                visible: row.detail.length > 0
                text: row.detail
                font.family: Theme.monoFont
                font.pixelSize: 11
                color: Theme.muted
                elide: Text.ElideRight
            }
        }

        RowLayout {
            id: actionRow
            spacing: 6
        }
    }

    OmDivider {
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: parent.bottom
    }
}
