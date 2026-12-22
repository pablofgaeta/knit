import QtQuick
import QtQuick.Layouts
import Quickshell
import Quickshell.Wayland
import "../../theme"
import "../../services"
import "../../components"

PanelWindow {
    id: root

    required property var modelData
    screen: modelData

    visible: ShellState.barVisible

    anchors {
        top: true
        left: true
        right: true
    }

    implicitHeight: Theme.barTotalHeight
    exclusionMode: ExclusionMode.Auto
    color: "transparent"

    WlrLayershell.namespace: "shell-bar"
    WlrLayershell.layer: WlrLayer.Top

    Item {
        id: barFrame

        anchors {
            top: parent.top
            left: parent.left
            right: parent.right
            topMargin: Theme.barMarginTop
            leftMargin: Theme.barMarginX
            rightMargin: Theme.barMarginX
        }
        height: Theme.barHeight

        // Left island: workspaces + active focus context
        Surface {
            anchors {
                left: parent.left
                top: parent.top
                bottom: parent.bottom
            }
            width: leftZone.width + Theme.spaceMd * 2
            surfaceRadius: Theme.barRadius
        }

        RowLayout {
            id: leftZone

            readonly property real maxAllowedWidth: Math.max(120, centerCluster.x - Theme.spaceMd * 3)

            anchors {
                left: parent.left
                verticalCenter: parent.verticalCenter
                leftMargin: Theme.spaceMd
            }
            width: Math.min(implicitWidth, Math.min(maxAllowedWidth, 460))
            spacing: Theme.spaceMd

            Item {
                Layout.preferredWidth: workspaceRow.implicitWidth
                Layout.preferredHeight: 24

                WheelHandler {
                    onWheel: event => {
                        if (event.angleDelta.y !== 0)
                            Compositor.stepWorkspace(event.angleDelta.y > 0 ? -1 : 1);
                    }
                }

                Row {
                    id: workspaceRow
                    spacing: 2

                    Repeater {
                        model: Compositor.workspaces

                        delegate: Item {
                            required property var modelData

                            readonly property bool isFocused: modelData.focused
                            readonly property bool isOccupied: modelData.occupied

                            width: Math.max(isFocused ? 28 : 22, wsLabel.implicitWidth + 12)
                            height: 24
                            clip: true

                            Behavior on width {
                                NumberAnimation {
                                    duration: Theme.animMedium
                                    easing.type: Easing.OutCubic
                                }
                            }

                            Rectangle {
                                anchors.fill: parent
                                radius: Theme.radiusSm
                                color: isFocused
                                    ? Theme.accentSoft
                                    : (wsMouse.containsMouse ? Theme.surfaceHover : "transparent")

                                Behavior on color {
                                    ColorAnimation { duration: Theme.animFast }
                                }
                            }

                            Text {
                                id: wsLabel
                                anchors.centerIn: parent
                                text: modelData.name
                                font.family: Theme.fontMono
                                font.pixelSize: Theme.textXs
                                font.weight: isFocused ? Font.DemiBold : Font.Normal
                                color: isFocused
                                    ? Theme.accent
                                    : (isOccupied ? Theme.inkPrimary : Theme.inkMuted)

                                Behavior on color {
                                    ColorAnimation { duration: Theme.animFast }
                                }
                            }

                            Rectangle {
                                anchors {
                                    bottom: parent.bottom
                                    horizontalCenter: parent.horizontalCenter
                                    bottomMargin: 2
                                }
                                width: isFocused ? 10 : (isOccupied ? 3 : 0)
                                height: 1.5
                                radius: 1
                                color: isFocused ? Theme.accent : Theme.inkMuted
                                opacity: isFocused ? 1.0 : 0.65

                                Behavior on width {
                                    NumberAnimation {
                                        duration: Theme.animMedium
                                        easing.type: Easing.OutCubic
                                    }
                                }
                            }

                            MouseArea {
                                id: wsMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: Compositor.focusWorkspace(modelData.id)
                            }
                        }
                    }
                }
            }

            Divider {
                vertical: true
                visible: Compositor.activeTitle.length > 0
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 6
                visible: Compositor.activeTitle.length > 0

                Text {
                    visible: Compositor.activeApp.length > 0
                    text: Compositor.activeApp
                    font.family: Theme.fontSerif
                    font.italic: true
                    font.pixelSize: Theme.textSm
                    color: Theme.inkSecondary
                    Layout.maximumWidth: 120
                    elide: Text.ElideRight
                }

                Text {
                    visible: Compositor.activeApp.length > 0
                    text: "·"
                    font.family: Theme.fontSans
                    font.pixelSize: Theme.textSm
                    color: Theme.inkMuted
                }

                Text {
                    Layout.fillWidth: true
                    text: Compositor.activeTitle
                    font.family: Theme.fontSans
                    font.pixelSize: Theme.textSm
                    font.weight: Font.Normal
                    color: Theme.inkPrimary
                    elide: Text.ElideRight
                }
            }
        }

        // Center island: quiet editorial time + date
        Surface {
            anchors {
                top: parent.top
                bottom: parent.bottom
                horizontalCenter: parent.horizontalCenter
            }
            width: centerCluster.implicitWidth + Theme.spaceSm
            surfaceRadius: Theme.barRadius
        }

        Item {
            id: centerCluster
            anchors.centerIn: parent
            implicitWidth: centerRow.implicitWidth + Theme.spaceMd * 2
            implicitHeight: 24

            Rectangle {
                anchors.fill: parent
                radius: Theme.radiusSm
                color: centerMouse.containsMouse ? Theme.surfaceHover : "transparent"

                Behavior on color {
                    ColorAnimation { duration: Theme.animFast }
                }
            }

            Row {
                id: centerRow
                anchors.centerIn: parent
                spacing: 8

                Text {
                    anchors.verticalCenter: parent.verticalCenter
                    text: Time.timeShort
                    font.family: Theme.fontMono
                    font.pixelSize: Theme.textSm
                    font.weight: Font.Medium
                    color: Theme.inkPrimary
                }

                Text {
                    anchors.verticalCenter: parent.verticalCenter
                    text: "·"
                    font.family: Theme.fontSans
                    font.pixelSize: Theme.textSm
                    color: Theme.inkMuted
                }

                Text {
                    anchors.verticalCenter: parent.verticalCenter
                    text: Time.dateShort
                    font.family: Theme.fontSerif
                    font.italic: true
                    font.pixelSize: Theme.textSm
                    color: Theme.inkSecondary
                }
            }

            MouseArea {
                id: centerMouse
                anchors.fill: parent
                hoverEnabled: true
                cursorShape: Qt.PointingHandCursor
                onClicked: ShellState.toggleDrawer()
            }
        }

        // Right island: optional user widgets + quiet status + drawer trigger
        Surface {
            anchors {
                right: parent.right
                top: parent.top
                bottom: parent.bottom
            }
            width: rightZone.width + Theme.spaceMd * 2
            surfaceRadius: Theme.barRadius
        }

        Row {
            id: rightZone
            readonly property real maxAllowedWidth: Math.max(120, barFrame.width - (centerCluster.x + centerCluster.width) - Theme.spaceMd * 3)

            anchors {
                right: parent.right
                verticalCenter: parent.verticalCenter
                rightMargin: Theme.spaceMd
            }
            spacing: Theme.spaceSm

            // Clip only excess user-widget width so Core controls (Keep|Undo, Audio, Drawer) stay visible.
            Row {
                id: userWidgetsRow
                anchors.verticalCenter: parent.verticalCenter
                spacing: Theme.spaceSm
                visible: Theme.userWidgets.length > 0 && width > 0
                width: Math.min(implicitWidth, Math.max(0, rightZone.maxAllowedWidth - coreRightRow.implicitWidth - Theme.spaceSm))
                clip: true

                Repeater {
                    model: Theme.userWidgets

                    delegate: UserWidgetSlot {
                        required property var modelData
                        anchors.verticalCenter: parent.verticalCenter
                        widgetName: String(modelData)
                    }
                }
            }

            Row {
                id: coreRightRow
                anchors.verticalCenter: parent.verticalCenter
                spacing: Theme.spaceSm

            // Quiet streaming status pill while an ACP turn is active.
            Item {
                visible: Agent.busy
                anchors.verticalCenter: parent.verticalCenter
                implicitWidth: busyRow.implicitWidth + 14
                implicitHeight: 24

                Rectangle {
                    anchors.fill: parent
                    radius: Theme.radiusSm
                    color: busyMouse.containsMouse ? Theme.surfaceHover : Theme.accentSoft

                    Behavior on color {
                        ColorAnimation { duration: Theme.animFast }
                    }
                }

                Row {
                    id: busyRow
                    anchors.centerIn: parent
                    spacing: 6

                    Rectangle {
                        anchors.verticalCenter: parent.verticalCenter
                        width: 5
                        height: 5
                        radius: 2.5
                        color: Theme.accent
                    }

                    TextMetrics {
                        id: busyMetrics
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.textXs
                        text: Agent.statusText || "Working…"
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: busyMetrics.text
                        font: busyMetrics.font
                        color: Theme.accent
                        elide: Text.ElideRight
                        width: Math.min(Math.ceil(Math.max(busyMetrics.width, busyMetrics.advanceWidth)) + 2, 160)
                    }
                }

                MouseArea {
                    id: busyMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    cursorShape: Qt.PointingHandCursor
                    onClicked: ShellState.setPromptOpen(true)
                }
            }

            // Quiet completion pill until the user views Ask Knit (or dismisses it).
            Item {
                id: completionPill
                readonly property bool isError: Agent.completionState === "error"
                visible: !Agent.busy && Agent.hasUnreadCompletion
                anchors.verticalCenter: parent.verticalCenter
                implicitWidth: completionRow.implicitWidth + 14
                implicitHeight: 24

                Rectangle {
                    anchors.fill: parent
                    radius: Theme.radiusSm
                    color: completionMouse.containsMouse
                        ? Theme.surfaceHover
                        : (completionPill.isError ? Theme.warningSoft : Theme.successSoft)

                    Behavior on color {
                        ColorAnimation { duration: Theme.animFast }
                    }
                }

                Row {
                    id: completionRow
                    anchors.centerIn: parent
                    spacing: 5

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: completionPill.isError ? "!" : "✓"
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.textXs
                        font.weight: Font.DemiBold
                        color: completionPill.isError ? Theme.warning : Theme.success
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: completionPill.isError ? "Failed" : "Done"
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.textXs
                        font.weight: Font.Medium
                        color: completionPill.isError ? Theme.warning : Theme.success
                    }
                }

                MouseArea {
                    id: completionMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    acceptedButtons: Qt.LeftButton | Qt.RightButton | Qt.MiddleButton
                    cursorShape: Qt.PointingHandCursor
                    onClicked: mouse => {
                        if (mouse.button === Qt.RightButton || mouse.button === Qt.MiddleButton)
                            Agent.clearCompletion();
                        else
                            ShellState.setPromptOpen(true);
                    }
                }
            }

            // Quiet preview pill: "Previewing · Keep | Undo".
            Item {
                visible: !Agent.busy && Theme.previewing
                anchors.verticalCenter: parent.verticalCenter
                implicitWidth: previewRow.implicitWidth + 14
                implicitHeight: 24

                Rectangle {
                    anchors.fill: parent
                    radius: Theme.radiusSm
                    color: Theme.surfaceHover
                    border.width: 1
                    border.color: Theme.dividerColor
                }

                Row {
                    id: previewRow
                    anchors.centerIn: parent
                    spacing: 6

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: "Previewing"
                        font.family: Theme.fontSerif
                        font.italic: true
                        font.pixelSize: Theme.textXs
                        color: Theme.inkSecondary
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: "Keep"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        font.weight: Font.Medium
                        color: keepBarMouse.containsMouse ? Theme.inkPrimary : Theme.accent

                        MouseArea {
                            id: keepBarMouse
                            anchors.fill: parent
                            anchors.margins: -3
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.overlayAction("keep", "")
                        }
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: "|"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: "Undo"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: undoBarMouse.containsMouse ? Theme.inkPrimary : Theme.inkSecondary

                        MouseArea {
                            id: undoBarMouse
                            anchors.fill: parent
                            anchors.margins: -3
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.overlayAction("undo", "")
                        }
                    }
                }
            }

            Divider {
                anchors.verticalCenter: parent.verticalCenter
                vertical: true
                visible: Agent.busy || Agent.hasUnreadCompletion || Theme.previewing
            }

            Item {
                visible: Audio.hasAudio
                anchors.verticalCenter: parent.verticalCenter
                implicitWidth: audioRow.implicitWidth + 14
                implicitHeight: 24

                Rectangle {
                    anchors.fill: parent
                    radius: Theme.radiusSm
                    color: audioMouse.containsMouse ? Theme.surfaceHover : "transparent"

                    Behavior on color {
                        ColorAnimation { duration: Theme.animFast }
                    }
                }

                Row {
                    id: audioRow
                    anchors.centerIn: parent
                    spacing: 5

                    Rectangle {
                        anchors.verticalCenter: parent.verticalCenter
                        width: 5
                        height: 5
                        radius: 2.5
                        color: Audio.muted ? Theme.warning : Theme.accent
                        opacity: Audio.muted ? 0.9 : 0.8
                    }

                    Text {
                        anchors.verticalCenter: parent.verticalCenter
                        text: Audio.muted ? "muted" : (Audio.volumePercent + "%")
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.textXs
                        color: Audio.muted ? Theme.warning : Theme.inkSecondary
                    }
                }

                MouseArea {
                    id: audioMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    acceptedButtons: Qt.LeftButton | Qt.RightButton | Qt.MiddleButton
                    cursorShape: Qt.PointingHandCursor

                    onClicked: mouse => {
                        if (mouse.button === Qt.RightButton || mouse.button === Qt.MiddleButton)
                            Audio.toggleMute();
                        else
                            ShellState.toggleDrawer();
                    }

                    onWheel: wheel => {
                        const step = wheel.angleDelta.y > 0 ? 0.04 : -0.04;
                        Audio.stepVolume(step);
                    }
                }
            }

            Divider {
                anchors.verticalCenter: parent.verticalCenter
                vertical: true
                visible: Audio.hasAudio
            }

            Item {
                anchors.verticalCenter: parent.verticalCenter
                width: 28
                height: 24

                Rectangle {
                    anchors.fill: parent
                    radius: Theme.radiusSm
                    color: ShellState.drawerOpen
                        ? Theme.accentSoft
                        : (drawerMouse.containsMouse ? Theme.surfaceHover : "transparent")

                    Behavior on color {
                        ColorAnimation { duration: Theme.animFast }
                    }
                }

                Column {
                    anchors.centerIn: parent
                    spacing: 4

                    Rectangle {
                        width: 12
                        height: 1.5
                        radius: 1
                        color: ShellState.drawerOpen ? Theme.accent : Theme.inkPrimary
                        Behavior on color { ColorAnimation { duration: Theme.animFast } }
                    }

                    Rectangle {
                        width: ShellState.drawerOpen ? 12 : 8
                        height: 1.5
                        radius: 1
                        anchors.right: parent.right
                        color: ShellState.drawerOpen ? Theme.accent : Theme.inkSecondary
                        Behavior on width { NumberAnimation { duration: Theme.animFast; easing.type: Easing.OutCubic } }
                        Behavior on color { ColorAnimation { duration: Theme.animFast } }
                    }
                }

                MouseArea {
                    id: drawerMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    cursorShape: Qt.PointingHandCursor
                    onClicked: ShellState.toggleDrawer()
                }
            }
            }
        }
    }
}
