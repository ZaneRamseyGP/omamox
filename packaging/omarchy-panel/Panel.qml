import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

Panel {
  id: root
  moduleName: "dhh.omamox"
  ipcTarget: "dhh.omamox"
  manageIpc: false

  readonly property Item panelFlick: panel.loadedContent ? panel.loadedContent.panelFlick : null
  readonly property Item vmColumn: panel.loadedContent ? panel.loadedContent.vmColumn : null

  property string focusSection: "scratchGliff"
  property int vmIndex: 0
  property string keyStopName: "screen"
  property bool cursorActive: false

  readonly property color foreground: bar ? bar.foreground : Commons.Color.foreground
  readonly property color urgent: bar ? bar.urgent : Commons.Color.urgent
  readonly property color dim: Qt.darker(foreground, 1.55)
  readonly property color accent: Commons.Color.accent
  readonly property color runningGreen: "#34c759"
  readonly property string fontFamily: bar ? bar.fontFamily : Style.font.family
  readonly property color iconColor: omamox.daemonRunning && omamox.runningCount > 0 ? foreground : dim
  readonly property color barIconColor: omamox.daemonRunning && omamox.runningCount > 0 ? barForeground : Qt.darker(barForeground, 1.55)
  readonly property string badgeText: Model.headerBadge(omamox.installed, omamox.daemonRunning, omamox.runningCount, omamox.pool)
  readonly property string metaText: Model.headerMeta(
    omamox.installed,
    omamox.checkedInstall,
    omamox.daemonRunning,
    omamox.runningCount,
    omamox.vms.length,
    omamox.pool,
    omamox.host
  )
  readonly property bool headerHasCursor: cursorActive && focusSection === "header"

  function navSections() {
    var sections = ["header", "scratchGliff", "scratchTerminal"]
    if (omamox.installed && omamox.daemonRunning && omamox.vms.length > 0) sections.push("vms")
    sections.push("footer")
    return sections
  }

  function lineStops(section, index) {
    if (section === "vms") {
      var vm = omamox.vms[index]
      if (!vm) return ["row"]
      return vm.running ? ["screen", "terminal", "stop"] : ["start"]
    }
    if (section === "footer") return ["new", "open"]
    return ["row"]
  }

  function landingStop(section, index) {
    if (section === "vms") {
      var vm = omamox.vms[index]
      return vm && vm.running ? "screen" : "start"
    }
    if (section === "footer") return "new"
    return "row"
  }

  readonly property string keyStop: {
    var idx = focusSection === "vms" ? vmIndex : 0
    var stops = lineStops(focusSection, idx)
    return stops.indexOf(keyStopName) >= 0 ? keyStopName : stops[0]
  }

  function hasVmStop(index, stop) {
    return cursorActive && focusSection === "vms" && vmIndex === index && keyStop === stop
  }

  function hasFooterStop(stop) {
    return cursorActive && focusSection === "footer" && keyStop === stop
  }

  function ensureCursor() {
    if (vmIndex >= omamox.vms.length) vmIndex = Math.max(0, omamox.vms.length - 1)
    if (vmIndex < 0) vmIndex = 0
    var sections = navSections()
    if (sections.indexOf(focusSection) === -1) {
      focusSection = sections.length > 1 ? sections[1] : sections[0]
      keyStopName = landingStop(focusSection, vmIndex)
    }
  }

  function moveCursor(dx, dy) {
    cursorActive = true
    ensureCursor()
    if (dx !== 0 && dy === 0) {
      var idx = focusSection === "vms" ? vmIndex : 0
      var stops = lineStops(focusSection, idx)
      var pos = stops.indexOf(keyStop)
      keyStopName = stops[Math.max(0, Math.min(stops.length - 1, pos + dx))]
      return
    }
    if (dy !== 0) {
      var sections = navSections()
      var si = sections.indexOf(focusSection)
      if (dy < 0) {
        if (focusSection === "vms" && vmIndex > 0) vmIndex--
        else if (si > 0) {
          focusSection = sections[si - 1]
          if (focusSection === "vms") vmIndex = Math.max(0, omamox.vms.length - 1)
        }
      } else {
        if (focusSection === "vms" && vmIndex < omamox.vms.length - 1) vmIndex++
        else if (si !== -1 && si < sections.length - 1) {
          focusSection = sections[si + 1]
          if (focusSection === "vms") vmIndex = 0
        }
      }
      keyStopName = landingStop(focusSection, vmIndex)
      scrollCursorIntoView()
    }
  }

  function setSectionCursor(section, stop) {
    cursorActive = true
    focusSection = section
    keyStopName = stop || landingStop(section, 0)
  }

  function setVmCursor(index, stop) {
    cursorActive = true
    focusSection = "vms"
    vmIndex = index
    keyStopName = stop || landingStop("vms", index)
    scrollCursorIntoView()
  }

  function scrollItemIntoView(item) {
    if (!panelFlick || !item) return
    Qt.callLater(function() {
      if (!item || !panelFlick) return
      var margin = Style.space(6)
      var point = item.mapToItem(panelFlick.contentItem, 0, 0)
      var top = point.y
      var bottom = top + item.height
      var viewTop = panelFlick.contentY
      var viewBottom = viewTop + panelFlick.height
      var maxY = Math.max(0, panelFlick.contentHeight - panelFlick.height)
      if (top < viewTop + margin) panelFlick.contentY = Math.max(0, top - margin)
      else if (bottom > viewBottom - margin) panelFlick.contentY = Math.min(maxY, bottom + margin - panelFlick.height)
    })
  }

  function scrollCursorIntoView() {
    if (focusSection === "header" && panelFlick) {
      panelFlick.contentY = 0
      return
    }
    if (focusSection === "vms" && vmColumn && vmIndex >= 0 && vmIndex < vmColumn.children.length) {
      scrollItemIntoView(vmColumn.children[vmIndex])
    }
  }

  function triggerScratchGliff() {
    if (omamox.launchScratchGliff()) root.close()
  }

  function triggerScratchTerminal() {
    if (omamox.launchScratchTerminal()) root.close()
  }

  function triggerOpenScreen(vmName) {
    if (omamox.openScreen(vmName)) root.close()
  }

  function triggerOpenTerminal(vmName) {
    if (omamox.openTerminal(vmName)) root.close()
  }

  function triggerNewVm() {
    if (omamox.openApp(["--new"])) root.close()
  }

  function triggerOpenApp() {
    if (omamox.openApp([])) root.close()
  }

  function activateCursor() {
    ensureCursor()
    if (focusSection === "header") {
      omamox.refresh(true)
    } else if (focusSection === "scratchGliff") {
      triggerScratchGliff()
    } else if (focusSection === "scratchTerminal") {
      triggerScratchTerminal()
    } else if (focusSection === "vms") {
      var vm = omamox.vms[vmIndex]
      if (!vm) return
      if (vm.running) {
        if (keyStop === "terminal") triggerOpenTerminal(vm.name)
        else if (keyStop === "stop") omamox.stopVM(vm.name)
        else triggerOpenScreen(vm.name)
      } else {
        omamox.startVM(vm.name)
      }
    } else if (focusSection === "footer") {
      if (keyStop === "open") triggerOpenApp()
      else triggerNewVm()
    }
  }

  implicitWidth: button.implicitWidth
  implicitHeight: button.implicitHeight

  onOpenedChanged: if (opened) {
    cursorActive = false
    focusSection = "scratchGliff"
    if (panelFlick) panelFlick.contentY = 0
    omamox.refresh(true)
    Qt.callLater(function() { if (panel.loadedContent) panel.loadedContent.forceActiveFocus() })
  }
  onVmIndexChanged: scrollCursorIntoView()

  Service {
    id: omamox
    panelOpen: root.opened
    settings: root.settings
  }

  Connections {
    target: omamox
    function onVmsChanged() { root.ensureCursor() }
    function onDaemonRunningChanged() { root.ensureCursor() }
  }

  ShellIpc {
    target: root.ipcTarget
    function open(): void { root.open() }
    function close(): void { root.close() }
    function show(): void { root.open() }
    function hide(): void { root.close() }
    function toggle(): void { root.toggle() }
    function refresh(): string { omamox.refresh(true); return "ok" }
    function scratchScreen(): string { return omamox.launchScratchGliff() ? "ok" : "unavailable" }
    function scratchControl(): string { return omamox.launchScratchGliff() ? "ok" : "unavailable" }
    function scratchGliff(): string { return omamox.launchScratchGliff() ? "ok" : "unavailable" }
    function scratchTerminal(): string { return omamox.launchScratchTerminal() ? "ok" : "unavailable" }
    function openApp(): string { return omamox.openApp([]) ? "ok" : "unavailable" }
    function newVm(): string { return omamox.openApp(["--new"]) ? "ok" : "unavailable" }
    function status(): string { return omamox.statusText }
  }

  BarIconButton {
    id: button
    anchors.fill: parent
    bar: root.bar
    labelText: !vertical && omamox.daemonRunning && omamox.runningCount > 0 ? String(omamox.runningCount) : ""
    iconComponent: Component {
      Item {
        OmamoxIcon {
          x: (parent.width - width) / 2
          y: (parent.height - height) / 2
          size: button.iconSize
          color: root.barIconColor
          opacity: omamox.daemonRunning && omamox.runningCount > 0 ? 1.0 : (omamox.daemonRunning ? 0.8 : 0.55)
        }
      }
    }
    onPressed: function(buttonCode) {
      if (buttonCode === Qt.RightButton) omamox.refresh(true)
      else if (buttonCode === Qt.MiddleButton) root.triggerOpenApp()
      else root.toggle()
    }
  }

  KeyboardPanel {
    id: panel
    anchorItem: button
    owner: root
    bar: root.bar
    open: root.opened
    focusTarget: panel.loadedContent
    contentWidth: panel.fittedContentWidth(Style.space(390))
    contentHeight: panel.fittedContentHeight(panel.loadedContentHeight, Style.space(580))

    content: PanelKeyCatcher {
      id: keyCatcher
      property alias panelFlick: panelFlick
      property alias vmColumn: vmColumn
      implicitHeight: column.implicitHeight
      anchors.fill: parent
      onMoveRequested: function(dx, dy) {
        if (!root.cursorActive) {
          root.cursorActive = true
          root.ensureCursor()
          return
        }
        root.moveCursor(dx, dy)
      }
      onActivateRequested: if (root.cursorActive) root.activateCursor()
      onCloseRequested: root.close()
      onTabRequested: function(direction) { root.switchPanel(direction) }
      onTextKey: function(t) {
        if (t === "r" || t === "R") omamox.refresh(true)
        else if (t === "s" || t === "S" || t === "c" || t === "C" || t === "g" || t === "G") root.triggerScratchGliff()
        else if (t === "t" || t === "T") root.triggerScratchTerminal()
        else if (t === "n" || t === "N") root.triggerNewVm()
        else if (t === "o" || t === "O") root.triggerOpenApp()
      }

      Flickable {
        id: panelFlick
        anchors.fill: parent
        contentWidth: width
        contentHeight: column.implicitHeight
        clip: true
        boundsBehavior: Flickable.StopAtBounds
        flickableDirection: Flickable.VerticalFlick
        interactive: contentHeight > height
        ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

        Column {
          id: column
          width: panelFlick.width
          spacing: Style.space(12)

          Item {
            id: header
            width: parent.width
            implicitHeight: hero.implicitHeight
            // Exposed for trailingControl, whose `root` resolves to PanelHero.
            readonly property bool ringVisible: root.headerHasCursor
            function focusHeader() { root.setSectionCursor("header", "row") }
            function triggerRefresh() { omamox.refresh(true) }

            PanelHero {
              id: hero
              width: parent.width
              title: "Omamox"
              detail: root.badgeText
              meta: root.metaText
              foreground: root.foreground
              fontFamily: root.fontFamily
              iconOpacity: omamox.daemonRunning ? 1.0 : 0.55
              iconComponent: Component {
                OmamoxIcon {
                  size: Style.font.display
                  color: root.iconColor
                }
              }
              trailingControl: Component {
                PanelActionButton {
                  iconText: "󰑐"
                  tooltipText: "Refresh (R)"
                  foreground: hero.foreground
                  fontFamily: hero.fontFamily
                  hasCursor: header.ringVisible
                  enabled: !omamox.refreshing
                  onHovered: function(on) { if (on) header.focusHeader() }
                  onClicked: header.triggerRefresh()
                }
              }
            }
          }

          Column {
            width: parent.width
            spacing: Style.space(6)

            ScratchActionRow {
              width: parent.width
              sectionName: "scratchGliff"
              glyph: "⚡"
              title: "Scratch Tiny · Screen"
              subtitle: Model.scratchHint(omamox.installed, omamox.daemonRunning, omamox.hasBaseImage, "Disposable desktop · destroys on close")
              enabledAction: omamox.canLaunchScratch
              onTriggered: root.triggerScratchGliff()
            }

            ScratchActionRow {
              width: parent.width
              sectionName: "scratchTerminal"
              glyph: ">_"
              title: "Scratch Tiny · Terminal"
              subtitle: Model.scratchHint(omamox.installed, omamox.daemonRunning, omamox.hasBaseImage, "Disposable SSH · destroys on exit")
              enabledAction: omamox.canLaunchScratch
              onTriggered: root.triggerScratchTerminal()
            }
          }

          PanelSeparator {
            foreground: root.foreground
          }

          Column {
            width: parent.width
            spacing: Style.space(8)

            RowLayout {
              width: parent.width
              spacing: Style.space(8)

              PanelSectionHeader {
                text: "Instances"
                foreground: root.foreground
                fontFamily: root.fontFamily
              }

              Item { Layout.fillWidth: true }

              Text {
                visible: omamox.daemonRunning && omamox.vms.length > 0
                textFormat: Text.PlainText
                text: omamox.runningCount + "/" + omamox.vms.length
                color: root.dim
                font.family: root.fontFamily
                font.pixelSize: Style.font.caption
              }
            }

            Text {
              visible: !omamox.installed || !omamox.daemonRunning || omamox.vms.length === 0
              width: parent.width
              textFormat: Text.PlainText
              text: !omamox.installed
                ? "Install omamox to manage Omarchy VMs"
                : (!omamox.daemonRunning
                  ? "Omamox daemon is stopped"
                  : "No instances yet — launch a Scratch Tiny or click + New VM")
              color: root.dim
              font.family: root.fontFamily
              font.pixelSize: Style.font.bodySmall
              wrapMode: Text.WordWrap
              horizontalAlignment: Text.AlignHCenter
              topPadding: Style.space(6)
              bottomPadding: Style.space(6)
            }

            Column {
              id: vmColumn
              visible: omamox.installed && omamox.daemonRunning && omamox.vms.length > 0
              width: parent.width
              spacing: Style.space(6)

              Repeater {
                model: omamox.vms
                VmRow {
                  required property var modelData
                  required property int index
                  width: vmColumn.width
                  vm: modelData
                  rowIndex: index
                }
              }
            }
          }

          PanelSeparator {
            foreground: root.foreground
          }

          RowLayout {
            width: parent.width
            spacing: Style.space(8)

            FooterActionButton {
              Layout.fillWidth: true
              label: "+ New VM"
              stopName: "new"
              enabledAction: omamox.canOpenApp
              onTriggered: root.triggerNewVm()
            }

            FooterActionButton {
              Layout.fillWidth: true
              label: "Open App"
              stopName: "open"
              enabledAction: omamox.canOpenApp
              onTriggered: root.triggerOpenApp()
            }
          }

          Text {
            textFormat: Text.PlainText
            visible: omamox.actionStatus !== "" || omamox.lastError !== ""
            width: parent.width
            text: omamox.actionStatus !== "" ? omamox.actionStatus : omamox.lastError
            color: omamox.lastError !== "" && omamox.actionStatus === "" ? root.urgent : root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            wrapMode: Text.WordWrap
          }
        }
      }
    }
  }

  component ScratchActionRow: CursorSurface {
    id: actionRow
    property string sectionName: ""
    property string glyph: ""
    property string title: ""
    property string subtitle: ""
    property bool enabledAction: true
    signal triggered()

    bordered: true
    hasCursor: root.cursorActive && root.focusSection === sectionName
    foreground: root.foreground
    opacity: enabledAction ? 1.0 : 0.55
    implicitHeight: actionContent.implicitHeight + Style.space(14)

    MouseArea {
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: actionRow.enabledAction ? Qt.PointingHandCursor : Qt.ArrowCursor
      onEntered: root.setSectionCursor(actionRow.sectionName, "row")
      onClicked: if (actionRow.enabledAction) actionRow.triggered()
    }

    RowLayout {
      id: actionContent
      anchors.left: parent.left
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      anchors.leftMargin: Style.space(10)
      anchors.rightMargin: Style.space(10)
      spacing: Style.space(10)

      Text {
        textFormat: Text.PlainText
        text: actionRow.glyph
        color: actionRow.enabledAction ? root.accent : root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.subtitle
        font.bold: true
        Layout.preferredWidth: Style.space(22)
        horizontalAlignment: Text.AlignHCenter
        Layout.alignment: Qt.AlignVCenter
      }

      ColumnLayout {
        Layout.fillWidth: true
        spacing: Style.space(1)

        Text {
          textFormat: Text.PlainText
          Layout.fillWidth: true
          text: actionRow.title
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.body
          font.bold: true
          elide: Text.ElideRight
        }

        Text {
          textFormat: Text.PlainText
          Layout.fillWidth: true
          text: actionRow.subtitle
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          elide: Text.ElideRight
        }
      }
    }
  }

  component InlinePillButton: BorderSurface {
    id: pill
    property string label: ""
    property string tooltipText: ""
    property bool hasCursor: false
    property bool urgentHover: false
    signal clicked()
    signal hovered(bool isHovered)

    readonly property color hoverTint: urgentHover ? root.urgent : root.foreground
    readonly property bool hot: (pillMouse.containsMouse || hasCursor) && enabled

    implicitWidth: pillLabel.implicitWidth + Style.space(12)
    implicitHeight: Math.max(Style.space(22), pillLabel.implicitHeight + Style.space(6))
    radius: Style.cornerRadius
    color: hot ? Style.hoverFillFor(hoverTint, hoverTint) : "transparent"
    borderSpec: hot
      ? Border.controlSpec("hover-cursor", hoverTint, hoverTint)
      : Border.controlSpec("normal", root.foreground, root.accent)

    Behavior on color { ColorAnimation { duration: Style.duration(60) } }

    Text {
      id: pillLabel
      anchors.centerIn: parent
      textFormat: Text.PlainText
      text: pill.label
      color: pill.enabled ? (pill.hot && pill.urgentHover ? root.urgent : root.foreground) : root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      font.bold: true
    }

    MouseArea {
      id: pillMouse
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: pill.enabled ? Qt.PointingHandCursor : Qt.ArrowCursor
      enabled: pill.enabled
      onContainsMouseChanged: pill.hovered(containsMouse)
      onClicked: pill.clicked()
    }

    PanelToolTip {
      visible: pill.tooltipText !== "" && pillMouse.containsMouse
      text: pill.tooltipText
      fontFamily: root.fontFamily
    }
  }

  component VmRow: CursorSurface {
    id: vmRow
    property var vm: null
    property int rowIndex: 0

    readonly property string vmName: vm ? String(vm.name || "") : ""
    readonly property bool isRunning: vm ? vm.running === true : false
    readonly property bool isPending: vm ? (vm.busyState === true || omamox.pendingVmName === vmName) : false
    readonly property color dotColor: {
      if (!vm) return root.dim
      if (vm.running) return root.runningGreen
      if (vm.busyState || vm.state === "paused") return Commons.Color.warning
      if (vm.state === "error") return root.urgent
      return Qt.alpha(root.foreground, 0.28)
    }

    hasCursor: root.cursorActive && root.focusSection === "vms" && root.vmIndex === rowIndex
    foreground: root.foreground
    implicitHeight: vmContent.implicitHeight + Style.space(12)

    MouseArea {
      anchors.fill: parent
      hoverEnabled: true
      acceptedButtons: Qt.NoButton
      onEntered: root.setVmCursor(vmRow.rowIndex)
    }

    RowLayout {
      id: vmContent
      anchors.left: parent.left
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      anchors.leftMargin: Style.space(10)
      anchors.rightMargin: Style.space(8)
      spacing: Style.space(8)

      Rectangle {
        Layout.preferredWidth: Style.space(7)
        Layout.preferredHeight: Style.space(7)
        radius: Style.space(7) / 2
        color: vmRow.dotColor
        Layout.alignment: Qt.AlignVCenter
      }

      ColumnLayout {
        Layout.fillWidth: true
        spacing: Style.space(1)

        Text {
          textFormat: Text.PlainText
          Layout.fillWidth: true
          text: vmRow.vmName
          color: vmRow.isRunning ? root.foreground : root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.body
          font.bold: vmRow.isRunning
          elide: Text.ElideRight
        }

        Text {
          textFormat: Text.PlainText
          Layout.fillWidth: true
          text: Model.vmSubtitle(vmRow.vm)
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          elide: Text.ElideRight
        }
      }

      Row {
        spacing: Style.space(4)
        Layout.alignment: Qt.AlignVCenter

        InlinePillButton {
          visible: vmRow.isRunning
          label: "Screen"
          tooltipText: "Open " + vmRow.vmName + " screen"
          hasCursor: root.hasVmStop(vmRow.rowIndex, "screen")
          enabled: !vmRow.isPending
          onHovered: function(on) { if (on) root.setVmCursor(vmRow.rowIndex, "screen") }
          onClicked: root.triggerOpenScreen(vmRow.vmName)
        }

        InlinePillButton {
          visible: vmRow.isRunning
          label: ">_"
          tooltipText: "Open " + vmRow.vmName + " terminal"
          hasCursor: root.hasVmStop(vmRow.rowIndex, "terminal")
          enabled: !vmRow.isPending
          onHovered: function(on) { if (on) root.setVmCursor(vmRow.rowIndex, "terminal") }
          onClicked: root.triggerOpenTerminal(vmRow.vmName)
        }

        PanelActionButton {
          visible: vmRow.isRunning
          iconText: "󰓛"
          tooltipText: "Stop " + vmRow.vmName
          foreground: root.foreground
          hoverColor: root.urgent
          fontFamily: root.fontFamily
          hasCursor: root.hasVmStop(vmRow.rowIndex, "stop")
          enabled: !vmRow.isPending && !omamox.actionBusy
          onHovered: function(on) { if (on) root.setVmCursor(vmRow.rowIndex, "stop") }
          onClicked: omamox.stopVM(vmRow.vmName)
        }

        InlinePillButton {
          visible: !vmRow.isRunning
          label: vmRow.isPending ? "…" : "Start"
          tooltipText: "Start " + vmRow.vmName
          hasCursor: root.hasVmStop(vmRow.rowIndex, "start")
          enabled: !vmRow.isPending && !omamox.actionBusy
          onHovered: function(on) { if (on) root.setVmCursor(vmRow.rowIndex, "start") }
          onClicked: omamox.startVM(vmRow.vmName)
        }
      }
    }
  }

  component FooterActionButton: CursorSurface {
    id: footerBtn
    property string label: ""
    property string stopName: ""
    property bool enabledAction: true
    signal triggered()

    bordered: true
    hasCursor: root.hasFooterStop(stopName)
    foreground: root.foreground
    opacity: enabledAction ? 1.0 : 0.55
    implicitHeight: footerText.implicitHeight + Style.space(12)

    Text {
      id: footerText
      anchors.centerIn: parent
      textFormat: Text.PlainText
      text: footerBtn.label
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      font.bold: true
    }

    MouseArea {
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: footerBtn.enabledAction ? Qt.PointingHandCursor : Qt.ArrowCursor
      enabled: footerBtn.enabledAction
      onEntered: root.setSectionCursor("footer", footerBtn.stopName)
      onClicked: footerBtn.triggered()
    }
  }
}
