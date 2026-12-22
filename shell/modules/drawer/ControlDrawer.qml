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

    readonly property bool isTargetScreen: Compositor.focusedMonitor.length > 0
        ? modelData.name === Compositor.focusedMonitor
        : (Quickshell.screens.length > 0 && modelData === Quickshell.screens[0])
    readonly property bool active: ShellState.drawerOpen && isTargetScreen

    anchors {
        top: true
        left: true
        right: true
        bottom: true
    }

    visible: active || card.opacity > 0.01
    exclusionMode: ExclusionMode.Ignore
    color: "transparent"

    WlrLayershell.namespace: "shell-drawer"
    WlrLayershell.layer: WlrLayer.Overlay
    WlrLayershell.keyboardFocus: active
        ? WlrKeyboardFocus.Exclusive
        : WlrKeyboardFocus.None

    property int openedWorkspaceId: 0
    property int observedWorkspaceId: 0
    property bool suppressWorkspaceGuard: false

    Connections {
        target: Compositor
        function onFocusedWorkspaceIdChanged() {
            if (root.active)
                root.observedWorkspaceId = Compositor.focusedWorkspaceId;
        }
    }

    onActiveChanged: {
        if (active) {
            openedWorkspaceId = Compositor.focusedWorkspaceId;
            observedWorkspaceId = Compositor.focusedWorkspaceId;
            suppressWorkspaceGuard = false;
            contentFlick.contentY = 0;
            drawerFocus.forceActiveFocus();
        } else {
            if (!suppressWorkspaceGuard && openedWorkspaceId > 0 && observedWorkspaceId > 0 && observedWorkspaceId !== openedWorkspaceId) {
                Compositor.guardDismissWorkspace(openedWorkspaceId, observedWorkspaceId);
            }
            suppressWorkspaceGuard = false;
        }
    }

    FocusScope {
        id: drawerFocus
        anchors.fill: parent
        focus: root.active

        Keys.onEscapePressed: ShellState.setDrawerOpen(false)

        MouseArea {
            anchors.fill: parent
            enabled: root.active
            onClicked: ShellState.setDrawerOpen(false)
        }

        Surface {
            id: card

            elevated: true
            surfaceRadius: Theme.radiusLg

            width: 348
            height: Math.min(Math.max(200, parent.height - Theme.barTotalHeight - Theme.spaceLg * 2), contentCol.implicitHeight + Theme.spaceLg * 2)

            anchors {
                top: parent.top
                right: parent.right
                topMargin: Theme.barTotalHeight + 10 + (root.active ? 0 : -8)
                rightMargin: Theme.barMarginX
            }

            opacity: root.active ? 1.0 : 0.0

            Behavior on opacity {
                NumberAnimation {
                    duration: Theme.animMedium
                    easing.type: Easing.OutCubic
                }
            }

            Behavior on anchors.topMargin {
                NumberAnimation {
                    duration: Theme.animMedium
                    easing.type: Easing.OutCubic
                }
            }

            MouseArea {
                anchors.fill: parent
            }

            Flickable {
                id: contentFlick
                anchors.fill: parent
                clip: true
                contentWidth: width
                contentHeight: contentCol.implicitHeight + Theme.spaceLg * 2
                boundsBehavior: Flickable.StopAtBounds
                interactive: contentHeight > height

                ColumnLayout {
                    id: contentCol
                    x: Theme.spaceLg
                    y: Theme.spaceLg
                    width: contentFlick.width - Theme.spaceLg * 2
                    spacing: Theme.spaceMd

                // 1. Editorial masthead
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2

                    Text {
                        text: Time.dateEditorial
                        font.family: Theme.fontSerif
                        font.pixelSize: Theme.textEditorial
                        color: Theme.inkPrimary
                    }

                    Text {
                        text: Time.timeFull + "  ·  workspace " + Compositor.focusedWorkspaceId
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }
                }

                Divider { Layout.fillWidth: true }

                // 2. OS polarity toggle (Light / Dark)
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: Theme.spaceSm

                    Text {
                        text: "THEME"
                        font.family: Theme.fontMono
                        font.pixelSize: 10
                        font.letterSpacing: 1.4
                        color: Theme.inkMuted
                    }

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 6

                        Repeater {
                            model: [
                                { id: "light", label: "Light" },
                                { id: "dark", label: "Dark" }
                            ]

                            delegate: Rectangle {
                                required property var modelData
                                readonly property bool selected: Theme.colorScheme === modelData.id

                                Layout.fillWidth: true
                                height: 28
                                radius: Theme.radiusSm
                                color: selected
                                    ? Theme.accentSoft
                                    : (schemeMouse.containsMouse ? Theme.surfaceHover : "transparent")
                                border.width: 1
                                border.color: selected ? Theme.accent : Theme.dividerColor

                                Behavior on color { ColorAnimation { duration: Theme.animFast } }

                                Text {
                                    anchors.centerIn: parent
                                    text: modelData.label
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textXs
                                    font.weight: selected ? Font.Medium : Font.Normal
                                    color: selected ? Theme.accent : Theme.inkSecondary
                                }

                                MouseArea {
                                    id: schemeMouse
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: Theme.setColorScheme(modelData.id)
                                }
                            }
                        }
                    }
                }

                Divider { Layout.fillWidth: true }

                // 3. Audio section (PipeWire)
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: Theme.spaceSm
                    visible: Audio.hasAudio

                    RowLayout {
                        Layout.fillWidth: true

                        Text {
                            text: "AUDIO"
                            font.family: Theme.fontMono
                            font.pixelSize: 10
                            font.letterSpacing: 1.4
                            color: Theme.inkMuted
                        }

                        Item { Layout.fillWidth: true }

                        Text {
                            text: Audio.muted ? "muted" : (Audio.volumePercent + "%")
                            font.family: Theme.fontMono
                            font.pixelSize: Theme.textXs
                            color: Audio.muted ? Theme.warning : Theme.inkSecondary
                        }
                    }

                    Text {
                        Layout.fillWidth: true
                        text: Audio.sinkLabel
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textSm
                        color: Theme.inkPrimary
                        elide: Text.ElideRight
                    }

                    EditorialSlider {
                        Layout.fillWidth: true
                        value: Audio.volume
                        dimmed: Audio.muted
                        onMoved: v => Audio.setVolume(v)
                    }

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 6

                        Rectangle {
                            Layout.fillWidth: true
                            height: 26
                            radius: Theme.radiusSm
                            color: Audio.muted
                                ? Theme.accentSoft
                                : (muteMouse.containsMouse ? Theme.surfaceHover : "transparent")
                            border.width: 1
                            border.color: Audio.muted ? Theme.warning : Theme.dividerColor

                            Text {
                                anchors.centerIn: parent
                                text: Audio.muted ? "Unmute Output" : "Mute Output"
                                font.family: Theme.fontSans
                                font.pixelSize: Theme.textXs
                                color: Audio.muted ? Theme.warning : Theme.inkSecondary
                            }

                            MouseArea {
                                id: muteMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: Audio.toggleMute()
                            }
                        }

                        Rectangle {
                            visible: Audio.hasMic
                            Layout.fillWidth: true
                            height: 26
                            radius: Theme.radiusSm
                            color: Audio.micMuted
                                ? Theme.accentSoft
                                : (micMouse.containsMouse ? Theme.surfaceHover : "transparent")
                            border.width: 1
                            border.color: Audio.micMuted ? Theme.warning : Theme.dividerColor

                            Text {
                                anchors.centerIn: parent
                                text: Audio.micMuted ? "Mic Muted" : "Mute Mic"
                                font.family: Theme.fontSans
                                font.pixelSize: Theme.textXs
                                color: Audio.micMuted ? Theme.warning : Theme.inkSecondary
                            }

                            MouseArea {
                                id: micMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: Audio.toggleMicMute()
                            }
                        }
                    }
                }

                Divider {
                    Layout.fillWidth: true
                    visible: Audio.hasAudio
                }

                // 4. Open windows overview
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: Theme.spaceSm

                    RowLayout {
                        Layout.fillWidth: true

                        Text {
                            text: "WINDOWS"
                            font.family: Theme.fontMono
                            font.pixelSize: 10
                            font.letterSpacing: 1.4
                            color: Theme.inkMuted
                        }

                        Item { Layout.fillWidth: true }

                        Text {
                            text: Compositor.toplevels.length + " open"
                            font.family: Theme.fontMono
                            font.pixelSize: Theme.textXs
                            color: Theme.inkMuted
                        }
                    }

                    ListView {
                        Layout.fillWidth: true
                        Layout.preferredHeight: Math.min(180, Math.max(28, contentHeight))
                        clip: true
                        spacing: 3
                        model: Compositor.toplevels

                        delegate: Rectangle {
                            required property var modelData

                            width: ListView.view ? ListView.view.width : 0
                            height: 28
                            radius: Theme.radiusSm
                            color: modelData.active
                                ? Theme.surfaceActive
                                : (winMouse.containsMouse ? Theme.surfaceHover : "transparent")

                            RowLayout {
                                anchors.fill: parent
                                anchors.leftMargin: 8
                                anchors.rightMargin: 8
                                spacing: 8

                                Text {
                                    text: String(modelData.workspaceId)
                                    font.family: Theme.fontMono
                                    font.pixelSize: Theme.textXs
                                    color: modelData.active ? Theme.accent : Theme.inkMuted
                                }

                                Text {
                                    visible: modelData.app.length > 0
                                    text: modelData.app
                                    font.family: Theme.fontSerif
                                    font.italic: true
                                    font.pixelSize: Theme.textXs
                                    color: Theme.inkSecondary
                                    Layout.maximumWidth: 88
                                    elide: Text.ElideRight
                                }

                                Text {
                                    Layout.fillWidth: true
                                    text: modelData.title
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textXs
                                    color: modelData.active ? Theme.inkPrimary : Theme.inkSecondary
                                    elide: Text.ElideRight
                                }
                            }

                            MouseArea {
                                id: winMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: {
                                    root.suppressWorkspaceGuard = true;
                                    Compositor.focusWindow(modelData.address);
                                    ShellState.setDrawerOpen(false);
                                }
                            }
                        }
                    }
                }

                Divider { Layout.fillWidth: true }

                // 5. Quiet utility footer
                RowLayout {
                    Layout.fillWidth: true

                    Text {
                        text: "knit · " + Compositor.backend
                        font.family: Theme.fontMono
                        font.pixelSize: 10
                        color: Theme.inkMuted
                    }

                    Item { Layout.fillWidth: true }

                    Text {
                        text: "Ask"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: askMouse.containsMouse ? Theme.inkPrimary : Theme.accent

                        MouseArea {
                            id: askMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: ShellState.setPromptOpen(true)
                        }
                    }

                    Text {
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        text: "Reload"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: reloadMouse.containsMouse ? Theme.inkPrimary : Theme.inkSecondary

                        MouseArea {
                            id: reloadMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Quickshell.reload(false)
                        }
                    }

                    Text {
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        text: "Close"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: closeMouse.containsMouse ? Theme.inkPrimary : Theme.inkSecondary

                        MouseArea {
                            id: closeMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: ShellState.setDrawerOpen(false)
                        }
                    }
                }
                }
            }
        }
    }
}
