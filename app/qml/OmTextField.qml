import QtQuick
import QtQuick.Controls

TextField {
    id: field

    property bool monospace: false

    implicitHeight: 32
    leftPadding: 10
    rightPadding: 10
    font.family: monospace ? Theme.monoFont : Theme.uiFont
    font.pixelSize: 13
    color: Theme.foreground
    placeholderTextColor: Theme.muted
    selectionColor: Qt.alpha(Theme.accent, 0.35)
    selectedTextColor: Theme.foreground
    selectByMouse: true
    hoverEnabled: true

    background: Rectangle {
        radius: 6
        color: Qt.alpha(Theme.foreground, 0.04)
        border.width: 1
        border.color: field.activeFocus ? Theme.accent : (field.hovered ? Theme.borderStrong : Theme.border)

        Behavior on border.color { ColorAnimation { duration: 100 } }
    }
}
