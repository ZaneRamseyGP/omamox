import QtQuick

// One rounded track with a sliding pill. Controlled: bind `value` and update it in onActivated.
// `model` is a list of { value, label }. Set `fill` to spread the segments evenly across the width.
Item {
    id: control

    property var model: []
    property var value
    property bool compact: false
    property bool fill: false
    signal activated(var value)

    readonly property int currentIndex: {
        for (var i = 0; i < model.length; ++i) {
            if (model[i].value === value) return i
        }
        return -1
    }

    // Animated selection position, so the pill slides between segments but never lags a resize.
    property real slide: currentIndex
    Behavior on slide { NumberAnimation { duration: 140; easing.type: Easing.OutCubic } }

    function between(prop) {
        if (segments.count === 0 || slide < 0) return 0
        var from = segments.itemAt(Math.floor(slide))
        var to = segments.itemAt(Math.ceil(slide))
        if (!from || !to) return 0
        return from[prop] + (to[prop] - from[prop]) * (slide - Math.floor(slide))
    }

    function step(delta) {
        var next = currentIndex + delta
        if (next >= 0 && next < model.length) activated(model[next].value)
    }

    implicitWidth: fill ? 240 : row.implicitWidth + 4
    implicitHeight: compact ? 26 : 30
    activeFocusOnTab: true
    Keys.onLeftPressed: step(-1)
    Keys.onRightPressed: step(1)

    Rectangle {
        anchors.fill: parent
        radius: 7
        color: Qt.alpha(Theme.foreground, 0.06)
        border.width: control.activeFocus ? 2 : 0
        border.color: Qt.alpha(Theme.accent, 0.55)
    }

    Rectangle {
        visible: control.currentIndex >= 0
        x: 2 + control.between("x")
        y: 2
        width: control.between("width")
        height: parent.height - 4
        radius: 5
        color: Theme.isLight ? Theme.background : Qt.alpha(Theme.foreground, 0.11)
        border.width: 1
        border.color: Theme.border
    }

    Row {
        id: row
        x: 2
        y: 2
        height: parent.height - 4

        Repeater {
            id: segments
            model: control.model

            delegate: Item {
                required property var modelData
                required property int index

                width: control.fill ? (control.width - 4) / control.model.length
                                    : label.implicitWidth + (control.compact ? 24 : 28)
                height: row.height

                Text {
                    id: label
                    anchors.centerIn: parent
                    text: modelData.label
                    font.family: Theme.uiFont
                    font.pixelSize: control.compact ? 12 : 13
                    font.weight: Font.Medium
                    color: index === control.currentIndex || hover.hovered ? Theme.foreground : Theme.muted

                    Behavior on color { ColorAnimation { duration: 100 } }
                }

                HoverHandler {
                    id: hover
                    cursorShape: Qt.PointingHandCursor
                }

                TapHandler {
                    onTapped: control.activated(modelData.value)
                }
            }
        }
    }
}
