import QtQuick
import QtQuick.Controls

TextField {
    id: field

    property bool monospace: false

    implicitHeight: 34
    leftPadding: 10
    rightPadding: 10
    font.family: monospace ? Theme.monoFont : Theme.uiFont
    font.pixelSize: 13
    color: Theme.foreground
    placeholderTextColor: Theme.muted
    selectionColor: Theme.accent
    selectedTextColor: Theme.background
    selectByMouse: true

    background: Rectangle {
        radius: 6
        color: Theme.background
        border.width: 1
        border.color: field.activeFocus ? Theme.accent : Theme.border
    }
}
