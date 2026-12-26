import QtQuick

// Status dot. Set `status` to a VM state for its standard tone, or set `tone` directly.
Rectangle {
    property string status: ""
    property color tone: {
        if (status === "running") return Theme.green
        if (status === "starting" || status === "paused" || status === "stopping") return Theme.yellow
        if (status === "error") return Theme.red
        return Theme.muted
    }

    implicitWidth: 6
    implicitHeight: 6
    radius: width / 2
    color: tone
}
