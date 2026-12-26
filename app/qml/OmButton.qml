import QtQuick
import QtQuick.Controls

Button {
    id: control

    property string variant: "default" // "default" | "primary" | "ghost"
    property bool destructive: false
    property bool muted: false         // dim the label until hovered or focused
    property bool compact: false
    property string glyph: ""          // OmIcon name, shown before the text or on its own
    property string tip: ""            // tooltip text

    readonly property color tone: {
        if (!enabled) return Qt.alpha(Theme.foreground, 0.32)
        if (variant === "primary") return Theme.onAccent
        if (destructive) return Theme.red
        if (muted && !hovered && !visualFocus) return Theme.muted
        return Theme.foreground
    }

    implicitHeight: compact ? 26 : 30
    horizontalPadding: text.length > 0 ? (compact ? 10 : 12) : (implicitHeight - 16) / 2
    verticalPadding: 0
    spacing: 6
    font.family: Theme.uiFont
    font.pixelSize: compact ? 12 : 13
    font.weight: Font.Medium
    hoverEnabled: true

    Loader {
        active: control.tip.length > 0
        sourceComponent: OmToolTip {
            parent: control
            visible: control.hovered && !control.down
            text: control.tip
        }
    }

    contentItem: Item {
        implicitWidth: row.implicitWidth
        implicitHeight: row.implicitHeight

        Row {
            id: row
            anchors.centerIn: parent
            spacing: control.spacing

            OmIcon {
                anchors.verticalCenter: parent.verticalCenter
                visible: control.glyph.length > 0
                name: control.glyph
                color: control.tone
            }

            Text {
                anchors.verticalCenter: parent.verticalCenter
                visible: control.text.length > 0
                text: control.text
                font: control.font
                color: control.tone
            }
        }
    }

    background: Rectangle {
        radius: 6
        color: {
            if (control.variant === "primary") {
                if (!control.enabled) return Qt.alpha(Theme.foreground, 0.08)
                return control.down ? Qt.darker(Theme.accent, 1.12)
                     : (control.hovered ? Qt.lighter(Theme.accent, 1.07) : Theme.accent)
            }
            var ghost = control.variant === "ghost"
            var alpha = ghost ? 0 : 0.06
            if (control.enabled) {
                if (control.down) alpha = 0.16
                else if (control.hovered) alpha = 0.10
                if (control.destructive && !ghost) alpha += 0.04
            }
            return Qt.alpha(control.destructive ? Theme.red : Theme.foreground, alpha)
        }
        border.width: control.variant === "default" && !control.destructive ? 1 : 0
        border.color: Theme.border

        Behavior on color { ColorAnimation { duration: 100 } }

        Rectangle {
            visible: control.visualFocus
            anchors.fill: parent
            anchors.margins: -3
            radius: parent.radius + 3
            color: "transparent"
            border.width: 2
            border.color: Qt.alpha(Theme.accent, 0.55)
        }
    }
}
