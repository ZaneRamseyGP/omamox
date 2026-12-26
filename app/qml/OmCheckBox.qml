import QtQuick
import QtQuick.Controls

CheckBox {
    id: control

    implicitHeight: 28
    padding: 0
    spacing: 9
    font.family: Theme.uiFont
    font.pixelSize: 13
    hoverEnabled: true

    indicator: Rectangle {
        implicitWidth: 16
        implicitHeight: 16
        y: (control.height - height) / 2
        radius: 4
        color: control.checked ? Theme.accent : Qt.alpha(Theme.foreground, 0.04)
        border.width: 1
        border.color: control.checked ? Theme.accent
                    : (control.hovered || control.visualFocus ? Theme.muted : Theme.borderStrong)
        opacity: control.enabled ? 1 : 0.5

        Behavior on color { ColorAnimation { duration: 100 } }
        Behavior on border.color { ColorAnimation { duration: 100 } }

        OmIcon {
            anchors.centerIn: parent
            visible: control.checked
            size: 12
            name: "check"
            color: Theme.onAccent
        }

        Rectangle {
            visible: control.visualFocus
            anchors.fill: parent
            anchors.margins: -3
            radius: parent.radius + 3
            color: "transparent"
            border.width: 2
            border.color: Qt.alpha(Theme.accent, 0.55)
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
