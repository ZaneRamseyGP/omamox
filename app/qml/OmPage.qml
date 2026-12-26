import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

// Scrollable page whose children stack in a centered, readable-width column.
ScrollView {
    id: page

    default property alias content: column.data
    property real maxContentWidth: 820

    clip: true
    contentWidth: availableWidth

    Item {
        width: page.availableWidth
        implicitHeight: column.implicitHeight + 64

        ColumnLayout {
            id: column
            anchors.horizontalCenter: parent.horizontalCenter
            y: 32
            width: Math.min(page.maxContentWidth, parent.width - 64)
            spacing: 0
        }
    }
}
