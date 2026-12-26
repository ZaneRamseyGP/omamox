import QtQuick

// Elevated surface for popups and dialogs: tonal fill, inner hairline, and a dark outer ring in place of a shadow.
Rectangle {
    property real cornerRadius: 8
    property color fill: Theme.surfaceAlt

    radius: cornerRadius + 1
    color: Qt.rgba(0, 0, 0, Theme.isLight ? 0.10 : 0.35)

    Rectangle {
        anchors.fill: parent
        anchors.margins: 1
        radius: parent.cornerRadius
        color: parent.fill
        border.width: 1
        border.color: Theme.borderStrong
    }
}
