import QtQuick

// Quiet inline tag. Use sparingly: one per item, and only when it adds information.
Rectangle {
    id: badge

    property string text: ""
    property color tone: Theme.muted

    implicitWidth: label.implicitWidth + 12
    implicitHeight: 18
    radius: 4
    color: Qt.alpha(tone, 0.12)

    Text {
        id: label
        anchors.centerIn: parent
        text: badge.text
        font.family: Theme.uiFont
        font.pixelSize: 11
        font.weight: Font.Medium
        color: badge.tone
    }
}
