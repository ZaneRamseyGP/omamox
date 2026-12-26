import QtQuick
import QtQuick.Layouts

// Form field: a quiet label, with an optional trailing hint, above its control (children).
ColumnLayout {
    id: field

    property string label: ""
    property string hint: ""

    Layout.fillWidth: true
    spacing: 6

    RowLayout {
        Layout.fillWidth: true
        spacing: 8

        Text {
            Layout.fillWidth: true
            text: field.label
            font.family: Theme.uiFont
            font.pixelSize: 12
            font.weight: Font.Medium
            color: Theme.muted
            elide: Text.ElideRight
        }

        Text {
            visible: field.hint.length > 0
            text: field.hint
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: Theme.muted
        }
    }
}
