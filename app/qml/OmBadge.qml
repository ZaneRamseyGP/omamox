import QtQuick

Rectangle {
    id: badge

    property string text: ""
    property color tone: Theme.accent
    property bool filled: false

    implicitWidth: label.implicitWidth + 14
    implicitHeight: 21
    radius: 10
    color: filled ? tone : Qt.rgba(tone.r, tone.g, tone.b, 0.14)
    border.width: filled ? 0 : 1
    border.color: Qt.rgba(tone.r, tone.g, tone.b, 0.35)

    Text {
        id: label
        anchors.centerIn: parent
        text: badge.text
        font.family: Theme.uiFont
        font.pixelSize: 11
        font.weight: Font.DemiBold
        color: badge.filled ? Theme.background : badge.tone
    }
}
