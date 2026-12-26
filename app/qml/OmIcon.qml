import QtQuick

// Stroked line icon on a 16px grid that follows the theme. Canvas keeps it crisp and clip-safe on every backend.
Canvas {
    id: icon

    property string name: ""
    property color color: Theme.muted
    property real size: 16

    readonly property var paths: ({
        "plus": "M8 3.5 V12.5 M3.5 8 H12.5",
        "close": "M4.5 4.5 L11.5 11.5 M11.5 4.5 L4.5 11.5",
        "check": "M3.5 8.5 L6.5 11.5 L12.5 5",
        "chevron-down": "M4.5 6.5 L8 10 L11.5 6.5",
        "chevron-right": "M6.5 4.5 L10 8 L6.5 11.5",
        "more": "M2.9 8 a.6 .6 0 1 0 1.2 0 a.6 .6 0 1 0 -1.2 0 M7.4 8 a.6 .6 0 1 0 1.2 0 a.6 .6 0 1 0 -1.2 0 M11.9 8 a.6 .6 0 1 0 1.2 0 a.6 .6 0 1 0 -1.2 0",
        "refresh": "M12.67 9.65 a4.95 4.95 0 1 1 -1.17 -5.15 L14.05 6.9 M14.05 3.6 V6.9 H10.75",
        "sparkle": "M8 2.5 L9.3 6.7 L13.5 8 L9.3 9.3 L8 13.5 L6.7 9.3 L2.5 8 L6.7 6.7 Z",
        "send": "M8 12.5 V3.5 M4.5 7 L8 3.5 L11.5 7",
        "stop": "M5 5 H11 V11 H5 Z"
    })

    implicitWidth: size
    implicitHeight: size
    onNameChanged: requestPaint()
    onColorChanged: requestPaint()

    onPaint: {
        var ctx = getContext("2d")
        ctx.reset()
        ctx.scale(width / 16, height / 16)
        ctx.strokeStyle = color
        ctx.lineWidth = 1.5
        ctx.lineCap = "round"
        ctx.lineJoin = "round"
        ctx.path = paths[name] || ""
        ctx.stroke()
    }
}
