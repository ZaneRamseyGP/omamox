import QtQuick
import QtQuick.Controls

// Themed tooltip that sits just below its parent and wraps long text.
ToolTip {
    id: tip

    y: parent ? parent.height + 6 : 0
    delay: 500
    margins: 6
    horizontalPadding: 9
    verticalPadding: 6
    contentWidth: Math.min(label.implicitWidth, 300)
    font.family: Theme.uiFont
    font.pixelSize: 12

    contentItem: Text {
        id: label
        text: tip.text
        font: tip.font
        color: Theme.foreground
        wrapMode: Text.WordWrap
    }

    background: OmSurface { cornerRadius: 5 }
}
