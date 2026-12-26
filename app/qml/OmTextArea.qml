import QtQuick
import QtQuick.Controls

// Monospace script editor that grows with its content, so the surrounding page is the only thing that scrolls.
TextArea {
    id: area

    property real minimumHeight: 96

    implicitHeight: Math.max(minimumHeight, contentHeight + topPadding + bottomPadding)
    padding: 10
    font.family: Theme.monoFont
    font.pixelSize: 12
    color: enabled ? Theme.foreground : Theme.muted
    placeholderTextColor: Theme.muted
    selectionColor: Qt.alpha(Theme.accent, 0.35)
    selectedTextColor: Theme.foreground
    selectByMouse: true
    wrapMode: TextEdit.Wrap
    hoverEnabled: true

    background: Rectangle {
        radius: 6
        color: Qt.alpha(Theme.foreground, 0.04)
        border.width: 1
        border.color: area.activeFocus ? Theme.accent : (area.hovered ? Theme.borderStrong : Theme.border)

        Behavior on border.color { ColorAnimation { duration: 100 } }
    }
}
