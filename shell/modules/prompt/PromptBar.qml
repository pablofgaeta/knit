import QtQuick
import QtQuick.Layouts
import QtQuick.Dialogs
import Quickshell
import Quickshell.Wayland
import "../../theme"
import "../../services"
import "../../components"

PanelWindow {
    id: root

    required property var modelData
    screen: modelData

    readonly property bool isTargetScreen: Compositor.focusedMonitor.length === 0
        || modelData.name === Compositor.focusedMonitor
    readonly property bool active: ShellState.promptOpen && isTargetScreen

    anchors {
        top: true
        left: true
        right: true
        bottom: true
    }

    visible: active || card.opacity > 0.01
    exclusionMode: ExclusionMode.Ignore
    color: "transparent"

    WlrLayershell.namespace: "shell-prompt"
    WlrLayershell.layer: WlrLayer.Overlay
    WlrLayershell.keyboardFocus: active
        ? WlrKeyboardFocus.Exclusive
        : WlrKeyboardFocus.None

    onActiveChanged: {
        if (active)
            promptInput.forceActiveFocus();
    }

    function submitPrompt(): void {
        if (Agent.busy)
            return;
        const text = promptInput.text.trim();
        if (text.length === 0 && Agent.attachments.length === 0)
            return;
        Agent.sendPrompt(text);
        promptInput.text = "";
    }

    function fileBasename(path: string): string {
        if (!path)
            return "";
        const parts = path.split("/");
        return parts[parts.length - 1] || path;
    }

    FileDialog {
        id: imagePicker
        title: "Attach image"
        fileMode: FileDialog.OpenFiles
        nameFilters: ["Images (*.png *.jpg *.jpeg *.webp *.gif)"]
        onAccepted: {
            for (let i = 0; i < selectedFiles.length; i++)
                Agent.addAttachment(String(selectedFiles[i]));
            if (root.active)
                promptInput.forceActiveFocus();
        }
        onRejected: {
            if (root.active)
                promptInput.forceActiveFocus();
        }
    }

    FocusScope {
        anchors.fill: parent
        focus: root.active

        Keys.onEscapePressed: ShellState.setPromptOpen(false)

        MouseArea {
            anchors.fill: parent
            onClicked: ShellState.setPromptOpen(false)
        }

        Surface {
            id: card

            elevated: true
            surfaceRadius: Theme.radiusLg
            border.color: dropArea.containsDrag ? Theme.accent : Theme.hairline

            width: Math.min(640, parent.width - Theme.spaceLg * 2)
            height: contentCol.implicitHeight + Theme.spaceMd * 2

            anchors {
                horizontalCenter: parent.horizontalCenter
                top: parent.top
                topMargin: Math.round(parent.height * 0.14) + (root.active ? 0 : -10)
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

            DropArea {
                id: dropArea
                anchors.fill: parent

                onDropped: drop => {
                    if (!drop.hasUrls)
                        return;
                    for (let i = 0; i < drop.urls.length; i++) {
                        const normalized = Agent.normalizePath(String(drop.urls[i]));
                        if (Agent.isImagePath(normalized))
                            Agent.addAttachment(normalized);
                    }
                }
            }

            ColumnLayout {
                id: contentCol
                anchors {
                    top: parent.top
                    left: parent.left
                    right: parent.right
                    margins: Theme.spaceMd
                }
                spacing: Theme.spaceSm

                // 1. Spotlight-sized input row
                RowLayout {
                    Layout.fillWidth: true
                    Layout.preferredHeight: 36
                    spacing: Theme.spaceSm

                    Rectangle {
                        width: 7
                        height: 7
                        radius: 3.5
                        color: {
                            if (Agent.lastError.length > 0 || !Agent.connected)
                                return Theme.warning;
                            if (Agent.busy)
                                return Theme.accent;
                            return Theme.inkMuted;
                        }
                        opacity: Agent.busy ? 1.0 : 0.75

                        Behavior on color {
                            ColorAnimation { duration: Theme.animFast }
                        }
                    }

                    Item {
                        Layout.fillWidth: true
                        Layout.fillHeight: true

                        Text {
                            anchors.verticalCenter: parent.verticalCenter
                            anchors.left: parent.left
                            visible: promptInput.text.length === 0
                            text: dropArea.containsDrag ? "Drop image to attach…" : "Ask knit…"
                            font.family: Theme.fontSerif
                            font.italic: true
                            font.pixelSize: Theme.textLg
                            color: dropArea.containsDrag ? Theme.accent : Theme.inkMuted
                        }

                        TextInput {
                            id: promptInput
                            anchors.fill: parent
                            verticalAlignment: TextInput.AlignVCenter
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textMd
                            color: Theme.inkPrimary
                            selectionColor: Theme.accentSoft
                            selectedTextColor: Theme.inkPrimary
                            clip: true
                            enabled: !Agent.busy

                            Keys.onReturnPressed: root.submitPrompt()
                            Keys.onEnterPressed: root.submitPrompt()
                            Keys.onEscapePressed: ShellState.setPromptOpen(false)
                            Keys.onPressed: event => {
                                if ((event.modifiers & Qt.ControlModifier) && event.key === Qt.Key_V) {
                                    event.accepted = true;
                                    Agent.pasteClipboardImage(() => promptInput.paste());
                                }
                            }
                        }
                    }

                    Rectangle {
                        implicitWidth: attachLabel.implicitWidth + 14
                        implicitHeight: 26
                        radius: Theme.radiusSm
                        color: attachMouse.containsMouse ? Theme.surfaceHover : "transparent"
                        border.width: 1
                        border.color: Theme.dividerColor

                        Text {
                            id: attachLabel
                            anchors.centerIn: parent
                            text: "+ Image"
                            font.family: Theme.fontMono
                            font.pixelSize: Theme.textXs
                            color: Theme.inkSecondary
                        }

                        MouseArea {
                            id: attachMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: imagePicker.open()
                        }
                    }

                    Rectangle {
                        visible: Agent.busy
                        implicitWidth: stopLabel.implicitWidth + 16
                        implicitHeight: 26
                        radius: Theme.radiusSm
                        color: stopMouse.containsMouse ? Theme.surfaceActive : Theme.surfaceHover
                        border.width: 1
                        border.color: Theme.warning

                        Text {
                            id: stopLabel
                            anchors.centerIn: parent
                            text: "Stop"
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textXs
                            font.weight: Font.Medium
                            color: Theme.warning
                        }

                        MouseArea {
                            id: stopMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.cancel()
                        }
                    }

                    Rectangle {
                        visible: !Agent.busy && (promptInput.text.trim().length > 0 || Agent.attachments.length > 0)
                        implicitWidth: sendLabel.implicitWidth + 16
                        implicitHeight: 26
                        radius: Theme.radiusSm
                        color: sendMouse.containsMouse ? Theme.surfaceActive : Theme.accentSoft
                        border.width: 1
                        border.color: Theme.accent

                        Text {
                            id: sendLabel
                            anchors.centerIn: parent
                            text: "Send"
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textXs
                            font.weight: Font.Medium
                            color: Theme.accent
                        }

                        MouseArea {
                            id: sendMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: root.submitPrompt()
                        }
                    }
                }

                // 2. Attached image preview chips
                Flow {
                    Layout.fillWidth: true
                    spacing: Theme.spaceXs
                    visible: Agent.attachments.length > 0

                    Repeater {
                        model: Agent.attachments

                        delegate: Rectangle {
                            required property var modelData
                            required property int index

                            implicitWidth: chipRow.implicitWidth + 10
                            implicitHeight: 34
                            radius: Theme.radiusSm
                            color: Theme.surfaceHover
                            border.width: 1
                            border.color: Theme.dividerColor

                            Row {
                                id: chipRow
                                anchors.centerIn: parent
                                spacing: 6

                                Rectangle {
                                    width: 24
                                    height: 24
                                    radius: 4
                                    clip: true
                                    color: Theme.surfaceActive
                                    anchors.verticalCenter: parent.verticalCenter

                                    Image {
                                        anchors.fill: parent
                                        source: "file://" + String(modelData)
                                        fillMode: Image.PreserveAspectCrop
                                        asynchronous: true
                                    }
                                }

                                Text {
                                    anchors.verticalCenter: parent.verticalCenter
                                    text: root.fileBasename(String(modelData))
                                    font.family: Theme.fontMono
                                    font.pixelSize: Theme.textXs
                                    color: Theme.inkSecondary
                                    elide: Text.ElideMiddle
                                    width: Math.min(implicitWidth, 140)
                                }

                                Text {
                                    anchors.verticalCenter: parent.verticalCenter
                                    text: "×"
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textMd
                                    color: rmMouse.containsMouse ? Theme.warning : Theme.inkMuted

                                    MouseArea {
                                        id: rmMouse
                                        anchors.fill: parent
                                        anchors.margins: -4
                                        hoverEnabled: true
                                        cursorShape: Qt.PointingHandCursor
                                        onClicked: Agent.removeAttachment(index)
                                    }
                                }
                            }
                        }
                    }
                }

                // 3. Frosted interactive permission card
                Rectangle {
                    Layout.fillWidth: true
                    visible: Agent.pendingPermission !== null
                    implicitHeight: permCol.implicitHeight + Theme.spaceMd * 2
                    radius: Theme.radiusMd
                    color: Theme.surfaceHover
                    border.width: 1
                    border.color: Theme.accent

                    ColumnLayout {
                        id: permCol
                        anchors {
                            top: parent.top
                            left: parent.left
                            right: parent.right
                            margins: Theme.spaceMd
                        }
                        spacing: Theme.spaceSm

                        Text {
                            text: "APPROVAL NEEDED"
                            font.family: Theme.fontMono
                            font.pixelSize: 10
                            font.letterSpacing: 1.4
                            color: Theme.accent
                        }

                        Text {
                            Layout.fillWidth: true
                            text: Agent.pendingPermission?.toolCall?.title || "Allow requested action?"
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textSm
                            color: Theme.inkPrimary
                            wrapMode: Text.Wrap
                        }

                        Flow {
                            Layout.fillWidth: true
                            spacing: Theme.spaceXs

                            Repeater {
                                model: Agent.pendingPermission?.options ?? []

                                delegate: Rectangle {
                                    required property var modelData
                                    readonly property bool isAllow: String(modelData.kind || modelData.optionId || "").toLowerCase().indexOf("allow") !== -1

                                    implicitWidth: optLabel.implicitWidth + 18
                                    implicitHeight: 28
                                    radius: Theme.radiusSm
                                    color: isAllow
                                        ? (optMouse.containsMouse ? Theme.surfaceActive : Theme.accentSoft)
                                        : (optMouse.containsMouse ? Theme.surfaceActive : "transparent")
                                    border.width: 1
                                    border.color: isAllow ? Theme.accent : Theme.dividerColor

                                    Text {
                                        id: optLabel
                                        anchors.centerIn: parent
                                        text: modelData.name || modelData.optionId
                                        font.family: Theme.fontSans
                                        font.pixelSize: Theme.textXs
                                        font.weight: isAllow ? Font.Medium : Font.Normal
                                        color: isAllow ? Theme.accent : Theme.inkSecondary
                                    }

                                    MouseArea {
                                        id: optMouse
                                        anchors.fill: parent
                                        hoverEnabled: true
                                        cursorShape: Qt.PointingHandCursor
                                        onClicked: Agent.respondPermission(
                                            Agent.pendingPermission.requestId,
                                            modelData.optionId,
                                            false
                                        )
                                    }
                                }
                            }

                            Rectangle {
                                implicitWidth: denyLabel.implicitWidth + 18
                                implicitHeight: 28
                                radius: Theme.radiusSm
                                color: denyMouse.containsMouse ? Theme.surfaceActive : "transparent"
                                border.width: 1
                                border.color: Theme.dividerColor

                                Text {
                                    id: denyLabel
                                    anchors.centerIn: parent
                                    text: "Cancel"
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textXs
                                    color: Theme.inkMuted
                                }

                                MouseArea {
                                    id: denyMouse
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: Agent.respondPermission(
                                        Agent.pendingPermission.requestId,
                                        "",
                                        true
                                    )
                                }
                            }
                        }
                    }
                }

                // 4. Progressive-disclosure conversation history
                Divider {
                    Layout.fillWidth: true
                    visible: Agent.messages.length > 0
                }

                ListView {
                    id: messageList
                    Layout.fillWidth: true
                    Layout.preferredHeight: Math.min(360, contentHeight)
                    visible: Agent.messages.length > 0
                    clip: true
                    spacing: Theme.spaceSm
                    model: Agent.messages

                    onContentHeightChanged: {
                        if (contentHeight > height)
                            contentY = contentHeight - height;
                    }

                    delegate: Item {
                        required property var modelData

                        width: ListView.view.width
                        implicitHeight: msgCard.implicitHeight

                        Rectangle {
                            id: msgCard
                            width: parent.width
                            implicitHeight: msgCol.implicitHeight + Theme.spaceSm * 2
                            radius: Theme.radiusSm
                            color: {
                                if (modelData.role === "user")
                                    return Theme.surfaceHover;
                                if (modelData.role === "system")
                                    return Theme.accentSoft;
                                return "transparent";
                            }
                            border.width: modelData.role === "system" ? 1 : 0
                            border.color: Theme.warning

                            ColumnLayout {
                                id: msgCol
                                anchors {
                                    top: parent.top
                                    left: parent.left
                                    right: parent.right
                                    margins: Theme.spaceSm
                                }
                                spacing: Theme.spaceXs

                                Flow {
                                    Layout.fillWidth: true
                                    spacing: Theme.spaceXs
                                    visible: (modelData.tools?.length ?? 0) > 0

                                    Repeater {
                                        model: modelData.tools ?? []

                                        delegate: Rectangle {
                                            required property var modelData

                                            implicitWidth: toolRow.implicitWidth + 12
                                            implicitHeight: 20
                                            radius: 4
                                            color: Theme.surfaceHover
                                            border.width: 1
                                            border.color: Theme.dividerColor

                                            Row {
                                                id: toolRow
                                                anchors.centerIn: parent
                                                spacing: 5

                                                Rectangle {
                                                    anchors.verticalCenter: parent.verticalCenter
                                                    width: 5
                                                    height: 5
                                                    radius: 2.5
                                                    color: modelData.status === "completed" ? Theme.inkMuted : Theme.accent
                                                }

                                                Text {
                                                    anchors.verticalCenter: parent.verticalCenter
                                                    text: modelData.title || "Tool"
                                                    font.family: Theme.fontMono
                                                    font.pixelSize: 10
                                                    color: Theme.inkSecondary
                                                }
                                            }
                                        }
                                    }
                                }

                                Row {
                                    spacing: Theme.spaceXs
                                    visible: (modelData.images?.length ?? 0) > 0

                                    Repeater {
                                        model: modelData.images ?? []

                                        delegate: Rectangle {
                                            required property var modelData
                                            width: 48
                                            height: 48
                                            radius: Theme.radiusSm
                                            clip: true
                                            border.width: 1
                                            border.color: Theme.dividerColor

                                            Image {
                                                anchors.fill: parent
                                                source: "file://" + String(modelData)
                                                fillMode: Image.PreserveAspectCrop
                                                asynchronous: true
                                            }
                                        }
                                    }
                                }

                                Text {
                                    Layout.fillWidth: true
                                    visible: (modelData.text || "").length > 0
                                    text: modelData.text || ""
                                    textFormat: modelData.role === "assistant" ? Text.MarkdownText : Text.PlainText
                                    wrapMode: Text.Wrap
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textSm
                                    color: modelData.role === "system" ? Theme.warning : Theme.inkPrimary
                                }
                            }
                        }
                    }
                }

                // 5. Quiet error banner
                Text {
                    Layout.fillWidth: true
                    visible: Agent.lastError.length > 0
                    text: Agent.lastError
                    font.family: Theme.fontMono
                    font.pixelSize: Theme.textXs
                    color: Theme.warning
                    wrapMode: Text.Wrap
                }

                // 6. Quiet utility footer
                Divider {
                    Layout.fillWidth: true
                    visible: footerRow.visible
                }

                RowLayout {
                    id: footerRow
                    Layout.fillWidth: true
                    visible: Agent.messages.length > 0 || Agent.busy || Theme.previewing || !Agent.connected

                    Text {
                        text: {
                            if (Agent.busy)
                                return Agent.statusText || "Working…";
                            if (!Agent.connected)
                                return "daemon offline · start with knit run";
                            return Agent.agentName || "knit";
                        }
                        font.family: Theme.fontMono
                        font.pixelSize: 10
                        color: Agent.connected ? Theme.inkMuted : Theme.warning
                    }

                    Item { Layout.fillWidth: true }

                    Text {
                        visible: Theme.previewing
                        text: "Keep"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        font.weight: Font.Medium
                        color: keepFootMouse.containsMouse ? Theme.inkPrimary : Theme.accent

                        MouseArea {
                            id: keepFootMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.overlayAction("keep", "")
                        }
                    }

                    Text {
                        visible: Theme.previewing
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        visible: Theme.previewing
                        text: "Undo"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: undoFootMouse.containsMouse ? Theme.inkPrimary : Theme.inkSecondary

                        MouseArea {
                            id: undoFootMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.overlayAction("undo", "")
                        }
                    }

                    Text {
                        visible: !Theme.previewing && Agent.messages.length > 0 && !Agent.busy
                        text: "Preview"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: prevFootMouse.containsMouse ? Theme.inkPrimary : Theme.accent

                        MouseArea {
                            id: prevFootMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.overlayAction("preview", "")
                        }
                    }

                    Text {
                        visible: Agent.messages.length > 0 && !Agent.busy
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        visible: Agent.messages.length > 0 && !Agent.busy
                        text: "New"
                        font.family: Theme.fontSans
                        font.pixelSize: Theme.textXs
                        color: resetFootMouse.containsMouse ? Theme.inkPrimary : Theme.inkSecondary

                        MouseArea {
                            id: resetFootMouse
                            anchors.fill: parent
                            hoverEnabled: true
                            cursorShape: Qt.PointingHandCursor
                            onClicked: Agent.resetSession()
                        }
                    }
                }
            }
        }
    }
}
