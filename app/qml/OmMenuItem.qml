import QtQuick
import QtQuick.Controls

MenuItem {
    id: item

    property bool destructive: false

    implicitHeight: 30
    height: visible ? implicitHeight : 0
    leftPadding: 10
    rightPadding: 10
    font.family: Theme.uiFont
    font.pixelSize: 13
    indicator: null
    arrow: null

    contentItem: Text {
        text: item.text
        font: item.font
        color: !item.enabled ? Qt.alpha(Theme.foreground, 0.32)
             : (item.destructive ? Theme.red : Theme.foreground)
        verticalAlignment: Text.AlignVCenter
        elide: Text.ElideRight
    }

    background: Rectangle {
        radius: 5
        color: Qt.alpha(item.destructive ? Theme.red : Theme.foreground, item.highlighted ? 0.10 : 0)
    }
}
