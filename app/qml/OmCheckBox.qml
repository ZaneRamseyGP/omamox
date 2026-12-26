import QtQuick
import QtQuick.Controls

CheckBox {
    id: control

    font.family: Theme.uiFont
    font.pixelSize: 13
    spacing: 8

    indicator: Rectangle {
        implicitWidth: 16
        implicitHeight: 16
        x: control.leftPadding
        y: (control.height - height) / 2
        radius: 4
        color: control.checked ? Theme.accent : Theme.background
        border.width: 1
        border.color: control.checked ? Theme.accent : Theme.borderStrong

        Text {
            anchors.centerIn: parent
            text: "✓"
            visible: control.checked
            font.pixelSize: 11
            font.weight: Font.Bold
            color: Theme.isLight ? "#ffffff" : Theme.background
        }
    }

    contentItem: Text {
        text: control.text
        font: control.font
        color: control.enabled ? Theme.foreground : Theme.muted
        verticalAlignment: Text.AlignVCenter
        leftPadding: control.indicator.width + control.spacing
    }
}
