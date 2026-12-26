import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

ApplicationWindow {
    id: win

    visible: true
    width: 1280
    height: 820
    minimumWidth: 920
    minimumHeight: 600
    title: "Omamox — " + (App.activeHost.name || "Local")
    color: Theme.background

    property string currentSection: "vm" // "vm" | "templates" | "settings"
    property string pendingDeleteVm: ""
    property bool pendingDeleteRunning: false

    Connections {
        target: App
        function onVmCreated(name) {
            win.currentSection = "vm"
        }
    }

    RowLayout {
        anchors.fill: parent
        spacing: 0

        Sidebar {
            id: sidebar
            Layout.preferredWidth: 268
            Layout.fillHeight: true
            currentSection: win.currentSection
            onOpenNewVm: newVmDialog.openWithDefaults("", "base")
            onOpenAddHost: hostDialog.openAdd()
            onSectionSelected: function(sec) {
                win.currentSection = sec
            }
        }

        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            // VM Detail View
            VmDetailView {
                anchors.fill: parent
                visible: win.currentSection === "vm" && App.selectedVmName.length > 0
                onRequestSaveAsTemplate: function(vmName) {
                    sealDialog.openForVm(vmName)
                }
                onRequestDeleteVm: function(vmName, running) {
                    win.pendingDeleteVm = vmName
                    win.pendingDeleteRunning = running
                    deleteConfirmDialog.open()
                }
            }

            // Empty State when no VM selected
            ColumnLayout {
                anchors.centerIn: parent
                spacing: 12
                visible: win.currentSection === "vm" && App.selectedVmName.length === 0

                Text {
                    Layout.alignment: Qt.AlignHCenter
                    text: App.connected ? "Virtual Omarchy" : "Hypervisor Disconnected"
                    font.family: Theme.uiFont
                    font.pixelSize: 22
                    font.weight: Font.Bold
                    color: Theme.foreground
                }

                Text {
                    Layout.alignment: Qt.AlignHCenter
                    text: App.connected
                        ? (App.vms.length > 0
                           ? "Select an instance from the sidebar or launch a new one."
                           : "No virtual machines yet on " + (App.activeHost.name || "this host") + ".")
                        : (App.connectionError.length > 0
                           ? App.connectionError
                           : "Start the local daemon (omamox daemon) or switch to a remote hypervisor.")
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    color: Theme.muted
                }

                RowLayout {
                    Layout.alignment: Qt.AlignHCenter
                    spacing: 8
                    Layout.topMargin: 6

                    OmButton {
                        text: "+ New VM"
                        variant: "primary"
                        enabled: App.connected
                        onClicked: newVmDialog.openWithDefaults("", "base")
                    }

                    OmButton {
                        text: "Manage Hosts"
                        onClicked: win.currentSection = "settings"
                    }

                    OmButton {
                        visible: !App.connected
                        text: "Retry Connection"
                        onClicked: App.refreshAll()
                    }
                }
            }

            // Templates View
            TemplatesView {
                anchors.fill: parent
                visible: win.currentSection === "templates"
                onNewVmFromTemplate: function(imageName, imageKind) {
                    newVmDialog.openWithDefaults(imageName, imageKind)
                }
            }

            // Settings & Defaults View
            SettingsView {
                anchors.fill: parent
                visible: win.currentSection === "settings"
                onOpenAddHost: hostDialog.openAdd()
                onOpenEditHost: function(hostData) {
                    hostDialog.openEdit(hostData)
                }
            }

            // Busy pill (bottom-left of main pane)
            Rectangle {
                visible: App.busyAction.length > 0
                anchors.left: parent.left
                anchors.bottom: parent.bottom
                anchors.margins: 16
                implicitWidth: busyText.implicitWidth + 24
                height: 32
                radius: 8
                color: Theme.surfaceAlt
                border.width: 1
                border.color: Theme.borderStrong

                Text {
                    id: busyText
                    anchors.centerIn: parent
                    text: "◌ " + App.busyAction
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.foreground
                }
            }

            // Floating Toast notification (bottom-right)
            Rectangle {
                visible: App.toastMessage.length > 0
                anchors.right: parent.right
                anchors.bottom: parent.bottom
                anchors.margins: 16
                implicitWidth: Math.min(460, toastRow.implicitWidth + 24)
                height: 36
                radius: 8
                color: Theme.surface
                border.width: 1
                border.color: App.toastIsError ? Theme.red : Theme.accent

                RowLayout {
                    id: toastRow
                    anchors.fill: parent
                    anchors.leftMargin: 12
                    anchors.rightMargin: 10
                    spacing: 8

                    Rectangle {
                        width: 8
                        height: 8
                        radius: 4
                        color: App.toastIsError ? Theme.red : Theme.green
                    }

                    Text {
                        text: App.toastMessage
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        color: Theme.foreground
                        elide: Text.ElideRight
                        Layout.fillWidth: true
                    }

                    Text {
                        text: "×"
                        font.pixelSize: 14
                        color: Theme.muted
                        MouseArea {
                            anchors.fill: parent
                            cursorShape: Qt.PointingHandCursor
                            onClicked: App.clearToast()
                        }
                    }
                }
            }
        }
    }

    // Modal Dialogs
    NewVmDialog {
        id: newVmDialog
    }

    HostDialog {
        id: hostDialog
    }

    SealTemplateDialog {
        id: sealDialog
    }

    Dialog {
        id: deleteConfirmDialog
        modal: true
        anchors.centerIn: parent
        width: 400
        padding: 0
        closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutside

        background: Rectangle {
            radius: 10
            color: Theme.surface
            border.width: 1
            border.color: Theme.borderStrong
        }

        contentItem: ColumnLayout {
            spacing: 12

            Text {
                Layout.topMargin: 18
                Layout.leftMargin: 18
                Layout.rightMargin: 18
                text: "Delete " + win.pendingDeleteVm + "?"
                font.family: Theme.uiFont
                font.pixelSize: 16
                font.weight: Font.Bold
                color: Theme.foreground
            }

            Text {
                Layout.fillWidth: true
                Layout.leftMargin: 18
                Layout.rightMargin: 18
                wrapMode: Text.WordWrap
                text: win.pendingDeleteRunning
                    ? "This instance is currently running. Deleting it will force-stop the VM and permanently remove its disk and snapshots."
                    : "This will permanently remove the VM disk and all its snapshots."
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.muted
            }

            RowLayout {
                Layout.fillWidth: true
                Layout.margins: 18
                spacing: 8

                Item { Layout.fillWidth: true }

                OmButton {
                    text: "Cancel"
                    onClicked: deleteConfirmDialog.close()
                }

                OmButton {
                    text: win.pendingDeleteRunning ? "Force Delete" : "Delete VM"
                    variant: "danger"
                    onClicked: {
                        App.deleteVm(win.pendingDeleteVm, win.pendingDeleteRunning)
                        deleteConfirmDialog.close()
                    }
                }
            }
        }
    }
}
