import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

Dialog {
    id: dlg

    modal: true
    anchors.centerIn: parent
    width: Math.min(580, parent ? parent.width - 48 : 580)
    height: Math.min(680, parent ? parent.height - 48 : 680)
    padding: 0
    closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutside

    property string sourceKind: "base" // "base" | "iso"
    property string selectedMode: "tiny" // "tiny" | "full"
    property string selectedPreset: "small"
    property string selectedRecipeName: ""
    property var selectedRecipePorts: []
    property bool advancedExpanded: false

    function applyRecipe(recipe) {
        if (selectedRecipeName === recipe.name) {
            selectedRecipeName = ""
            selectedRecipePorts = []
            cloudInitArea.text = App.defaults.default_cloud_init || ""
            return
        }
        selectedRecipeName = recipe.name || ""
        selectedRecipePorts = recipe.ports || []
        if (recipe.name && recipe.name.length > 0) {
            nameField.text = recipe.name
        }
        if (recipe.preset && recipe.preset.length > 0) {
            selectedPreset = recipe.preset
        }
        if (recipe.mode && (recipe.mode === "tiny" || recipe.mode === "full")) {
            selectedMode = recipe.mode
        }
        if (recipe.image && recipe.image.length > 0) {
            sourceKind = "base"
            var list = App.baseTemplates
            for (var i = 0; i < list.length; ++i) {
                if (list[i].name === recipe.image) {
                    sourceCombo.currentIndex = i
                    break
                }
            }
        }
        if (recipe.cloud_init && recipe.cloud_init.length > 0) {
            cloudInitArea.text = recipe.cloud_init
            advancedExpanded = true
        }
    }

    function openWithDefaults(preselectedImage, preselectedKind) {
        nameField.text = ""
        userField.text = "omarchy"
        passField.text = ""
        ephemeralCheck.checked = false
        uefiCheck.checked = true
        advancedExpanded = false
        selectedRecipeName = ""
        selectedRecipePorts = []

        isolateCheck.checked = App.defaults.isolate_network === true
        pureTsCheck.checked = App.defaults.pure_tailscale_ssh === true
        noAcceptRoutesCheck.checked = App.defaults.tailscale_accept_routes === false
        tsKeyField.text = ""
        cloudInitArea.text = App.defaults.default_cloud_init || ""

        sourceKind = (preselectedKind === "iso") ? "iso" : "base"
        selectedMode = "tiny"
        selectedPreset = "small"

        var list = (sourceKind === "iso") ? App.installerIsos : App.baseTemplates
        sourceCombo.currentIndex = 0
        if (preselectedImage && preselectedImage.length > 0) {
            for (var i = 0; i < list.length; ++i) {
                if (list[i].name === preselectedImage) {
                    sourceCombo.currentIndex = i
                    break
                }
            }
        }
        open()
        nameField.forceActiveFocus()
    }

    background: Rectangle {
        radius: 10
        color: Theme.surface
        border.width: 1
        border.color: Theme.borderStrong
    }

    contentItem: ColumnLayout {
        spacing: 0

        // Header
        Rectangle {
            Layout.fillWidth: true
            height: 52
            color: "transparent"

            RowLayout {
                anchors.fill: parent
                anchors.leftMargin: 18
                anchors.rightMargin: 14

                Text {
                    text: "New Virtual Machine"
                    font.family: Theme.uiFont
                    font.pixelSize: 16
                    font.weight: Font.Bold
                    color: Theme.foreground
                    Layout.fillWidth: true
                }

                OmButton {
                    text: "×"
                    compact: true
                    variant: "ghost"
                    onClicked: dlg.close()
                }
            }

            Rectangle {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.bottom: parent.bottom
                height: 1
                color: Theme.border
            }
        }

        // Scrollable form body
        ScrollView {
            Layout.fillWidth: true
            Layout.fillHeight: true
            clip: true
            contentWidth: availableWidth

            ColumnLayout {
                width: parent.width - 36
                x: 18
                y: 16
                spacing: 12

                // Prebuilt Recipes pill bar
                ColumnLayout {
                    visible: App.recipes.length > 0
                    Layout.fillWidth: true
                    spacing: 6

                    Text {
                        text: "Prebuilt Recipes"
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        font.weight: Font.Medium
                        color: Theme.muted
                    }

                    Flow {
                        Layout.fillWidth: true
                        spacing: 6

                        Repeater {
                            model: App.recipes
                            delegate: OmButton {
                                required property var modelData
                                compact: true
                                text: modelData.title || modelData.name || ""
                                variant: dlg.selectedRecipeName === modelData.name ? "primary" : "default"
                                ToolTip.visible: hovered && Boolean(modelData.description && modelData.description.length > 0)
                                ToolTip.text: modelData.description || ""
                                onClicked: dlg.applyRecipe(modelData)
                            }
                        }
                    }
                }

                // Name
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 4
                    Text {
                        text: "Instance Name"
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        font.weight: Font.Medium
                        color: Theme.muted
                    }
                    OmTextField {
                        id: nameField
                        Layout.fillWidth: true
                        placeholderText: ephemeralCheck.checked ? "Auto-generated (scratch-xxxx)" : "e.g. devbox-1"
                    }
                }

                // Source Kind (Base Template vs Installer ISO)
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 6

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 6

                        Text {
                            text: "Source"
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            font.weight: Font.Medium
                            color: Theme.muted
                            Layout.fillWidth: true
                        }

                        OmButton {
                            text: "Base Template"
                            compact: true
                            variant: dlg.sourceKind === "base" ? "primary" : "default"
                            onClicked: {
                                dlg.sourceKind = "base"
                                sourceCombo.currentIndex = 0
                            }
                        }

                        OmButton {
                            text: "Installer ISO" + (App.installerIsos.length > 0 ? (" (" + App.installerIsos.length + ")") : "")
                            compact: true
                            variant: dlg.sourceKind === "iso" ? "primary" : "default"
                            onClicked: {
                                dlg.sourceKind = "iso"
                                sourceCombo.currentIndex = 0
                            }
                        }
                    }

                    ComboBox {
                        id: sourceCombo
                        Layout.fillWidth: true
                        implicitHeight: 34
                        model: dlg.sourceKind === "iso" ? App.installerIsos : App.baseTemplates
                        textRole: "name"

                        contentItem: Text {
                            leftPadding: 10
                            rightPadding: 24
                            text: sourceCombo.count > 0
                                ? sourceCombo.displayText
                                : (dlg.sourceKind === "iso" ? "No installer ISOs imported" : "No base templates imported")
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            color: sourceCombo.count > 0 ? Theme.foreground : Theme.muted
                            verticalAlignment: Text.AlignVCenter
                            elide: Text.ElideRight
                        }

                        background: Rectangle {
                            radius: 6
                            color: Theme.background
                            border.width: 1
                            border.color: Theme.border
                        }

                        popup: Popup {
                            y: sourceCombo.height + 4
                            width: sourceCombo.width
                            padding: 4
                            background: Rectangle {
                                radius: 7
                                color: Theme.surface
                                border.width: 1
                                border.color: Theme.borderStrong
                            }
                            contentItem: ListView {
                                clip: true
                                implicitHeight: Math.min(200, contentHeight)
                                model: sourceCombo.popup.visible ? sourceCombo.delegateModel : null
                            }
                        }

                        delegate: ItemDelegate {
                            required property var modelData
                            required property int index
                            width: sourceCombo.width - 8
                            height: 32
                            contentItem: Text {
                                text: modelData.name + (modelData.description ? (" — " + modelData.description) : "")
                                font.family: Theme.uiFont
                                font.pixelSize: 12
                                color: Theme.foreground
                                verticalAlignment: Text.AlignVCenter
                                elide: Text.ElideRight
                            }
                            background: Rectangle {
                                radius: 5
                                color: parent.hovered ? Theme.surfaceHover : "transparent"
                            }
                        }
                    }
                }

                // Mode (Tiny/Cloud vs Full) + UEFI toggle
                RowLayout {
                    Layout.fillWidth: true
                    spacing: 8

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 4
                        Text {
                            text: "Mode"
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            font.weight: Font.Medium
                            color: Theme.muted
                        }
                        RowLayout {
                            spacing: 6
                            OmButton {
                                Layout.fillWidth: true
                                text: "Cloud / Tiny"
                                variant: dlg.selectedMode === "tiny" ? "primary" : "default"
                                onClicked: dlg.selectedMode = "tiny"
                            }
                            OmButton {
                                Layout.fillWidth: true
                                text: "Full Desktop"
                                variant: dlg.selectedMode === "full" ? "primary" : "default"
                                onClicked: dlg.selectedMode = "full"
                            }
                        }
                    }

                    OmCheckBox {
                        id: uefiCheck
                        Layout.alignment: Qt.AlignBottom
                        text: "UEFI"
                        checked: true
                    }
                }

                // Size Preset
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 4

                    Text {
                        text: "Preset"
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        font.weight: Font.Medium
                        color: Theme.muted
                    }

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 6

                        Repeater {
                            model: ["nano", "small", "medium", "large"]
                            delegate: OmButton {
                                required property string modelData
                                Layout.fillWidth: true
                                text: modelData.charAt(0).toUpperCase() + modelData.slice(1)
                                variant: dlg.selectedPreset === modelData ? "primary" : "default"
                                onClicked: dlg.selectedPreset = modelData
                            }
                        }
                    }
                }

                // Username & Password
                RowLayout {
                    Layout.fillWidth: true
                    spacing: 10

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 4
                        Text {
                            text: "Username"
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.muted
                        }
                        OmTextField {
                            id: userField
                            Layout.fillWidth: true
                            text: "omarchy"
                            placeholderText: "omarchy"
                        }
                    }

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 4
                        Text {
                            text: "Password (optional)"
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.muted
                        }
                        OmTextField {
                            id: passField
                            Layout.fillWidth: true
                            echoMode: TextInput.Password
                            placeholderText: "Passwordless SSH by default"
                        }
                    }
                }

                OmCheckBox {
                    id: ephemeralCheck
                    text: "Disposable (--rm scratch instance)"
                }

                // Collapsible Advanced / DevBox section
                Rectangle {
                    Layout.fillWidth: true
                    implicitHeight: advCol.implicitHeight + 16
                    radius: 8
                    color: Theme.surfaceAlt
                    border.width: 1
                    border.color: Theme.border

                    ColumnLayout {
                        id: advCol
                        anchors.fill: parent
                        anchors.margins: 8
                        spacing: 8

                        Rectangle {
                            Layout.fillWidth: true
                            height: 28
                            color: "transparent"

                            MouseArea {
                                anchors.fill: parent
                                cursorShape: Qt.PointingHandCursor
                                onClicked: dlg.advancedExpanded = !dlg.advancedExpanded
                            }

                            RowLayout {
                                anchors.fill: parent
                                anchors.leftMargin: 4
                                anchors.rightMargin: 4
                                Text {
                                    text: (dlg.advancedExpanded ? "▾ " : "▸ ") + "Advanced / DevBox (Isolation, Tailscale, Cloud-init)"
                                    font.family: Theme.uiFont
                                    font.pixelSize: 12
                                    font.weight: Font.DemiBold
                                    color: Theme.foreground
                                    Layout.fillWidth: true
                                }
                            }
                        }

                        ColumnLayout {
                            Layout.fillWidth: true
                            visible: dlg.advancedExpanded
                            spacing: 8

                            OmCheckBox {
                                id: isolateCheck
                                text: "Isolate guest network from host LAN / loopback"
                            }

                            OmCheckBox {
                                id: pureTsCheck
                                text: "Pure Tailscale SSH (disable sshd & host port forwarding)"
                            }

                            OmCheckBox {
                                id: noAcceptRoutesCheck
                                text: "No accept routes (omit --accept-routes)"
                            }

                            ColumnLayout {
                                Layout.fillWidth: true
                                spacing: 4
                                Text {
                                    text: "Tailscale One-Shot Auth Key (optional)"
                                    font.family: Theme.uiFont
                                    font.pixelSize: 11
                                    color: Theme.muted
                                }
                                OmTextField {
                                    id: tsKeyField
                                    Layout.fillWidth: true
                                    echoMode: TextInput.Password
                                    monospace: true
                                    placeholderText: "tskey-auth-..."
                                }
                            }

                            ColumnLayout {
                                Layout.fillWidth: true
                                spacing: 4
                                Text {
                                    text: "Cloud-init / Setup Script (#cloud-config or #!/bin/bash)"
                                    font.family: Theme.uiFont
                                    font.pixelSize: 11
                                    color: Theme.muted
                                }
                                Rectangle {
                                    Layout.fillWidth: true
                                    height: 110
                                    radius: 6
                                    color: Theme.background
                                    border.width: 1
                                    border.color: cloudInitArea.activeFocus ? Theme.accent : Theme.border

                                    ScrollView {
                                        anchors.fill: parent
                                        anchors.margins: 4
                                        clip: true
                                        TextArea {
                                            id: cloudInitArea
                                            font.family: Theme.monoFont
                                            font.pixelSize: 12
                                            color: Theme.foreground
                                            placeholderTextColor: Theme.muted
                                            placeholderText: "#!/bin/bash\nset -e\necho ready"
                                            selectByMouse: true
                                            background: null
                                        }
                                    }
                                }
                            }
                        }
                    }
                }

                Item { height: 8 }
            }
        }

        // Footer buttons
        Rectangle {
            Layout.fillWidth: true
            height: 54
            color: Theme.surfaceAlt

            Rectangle {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.top: parent.top
                height: 1
                color: Theme.border
            }

            RowLayout {
                anchors.fill: parent
                anchors.leftMargin: 18
                anchors.rightMargin: 18
                spacing: 8

                Item { Layout.fillWidth: true }

                OmButton {
                    text: "Cancel"
                    onClicked: dlg.close()
                }

                OmButton {
                    text: "Launch VM"
                    variant: "primary"
                    onClicked: {
                        var list = (dlg.sourceKind === "iso") ? App.installerIsos : App.baseTemplates
                        var chosen = (sourceCombo.currentIndex >= 0 && sourceCombo.currentIndex < list.length)
                            ? list[sourceCombo.currentIndex].name
                            : ""

                        var params = {
                            name: nameField.text.trim(),
                            sourceKind: dlg.sourceKind,
                            mode: dlg.selectedMode,
                            preset: dlg.selectedPreset,
                            uefi: uefiCheck.checked,
                            username: userField.text.trim(),
                            password: passField.text,
                            ephemeral: ephemeralCheck.checked,
                            startNow: true,
                            isolateNetwork: isolateCheck.checked,
                            pureTailscaleSsh: pureTsCheck.checked,
                            tailscaleAcceptRoutes: !noAcceptRoutesCheck.checked,
                            tailscaleAuthKey: tsKeyField.text.trim(),
                            cloudInit: cloudInitArea.text,
                            portForwards: dlg.selectedRecipePorts
                        }
                        if (dlg.sourceKind === "iso") {
                            params.iso = chosen
                        } else {
                            params.image = chosen
                        }
                        App.createVm(params)
                        dlg.close()
                    }
                }
            }
        }
    }
}
