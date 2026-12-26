import QtQuick
import QtQuick.Controls

Button {
    id: control

    property string variant: "default" // "default" | "primary" | "danger" | "ghost"
    property bool compact: false

    implicitHeight: compact ? 28 : 32
    leftPadding: compact ? 10 : 12
    rightPadding: compact ? 10 : 12
    font.family: Theme.uiFont
    font.pixelSize: compact ? 12 : 13
    font.weight: variant === "primary" ? Font.DemiBold : Font.Medium
    hoverEnabled: true

    contentItem: Text {
        text: control.text
        font: control.font
        color: {
            if (!control.enabled) return Theme.muted
            if (control.variant === "primary") return Theme.isLight ? "#ffffff" : Theme.background
            if (control.variant === "danger") return Theme.red
            return Theme.foreground
        }
        horizontalAlignment: Text.AlignHCenter
        verticalAlignment: Text.AlignVCenter
        elide: Text.ElideRight
    }

    background: Rectangle {
        radius: 6
        color: {
            if (!control.enabled) return Theme.surfaceAlt
            if (control.variant === "primary") {
                return control.down ? Qt.darker(Theme.accent, 1.15)
                     : (control.hovered ? Qt.lighter(Theme.accent, 1.08) : Theme.accent)
            }
            if (control.variant === "danger") {
                return control.hovered ? Qt.rgba(Theme.red.r, Theme.red.g, Theme.red.b, 0.16) : "transparent"
            }
            if (control.variant === "ghost") {
                return control.hovered ? Theme.surfaceHover : "transparent"
            }
            return control.down ? Theme.surfaceHover : (control.hovered ? Theme.surfaceHover : Theme.surfaceAlt)
        }
        border.width: control.variant === "ghost" ? 0 : 1
        border.color: {
            if (control.variant === "primary") return Theme.accent
            if (control.variant === "danger") return Qt.rgba(Theme.red.r, Theme.red.g, Theme.red.b, 0.45)
            return Theme.border
        }
    }
}
