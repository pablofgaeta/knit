import QtQuick
import QtQuick.Layouts
import Quickshell
import Quickshell.Wayland
import "../../theme"
import "../../services"
import "../../components"
import "PromptFormatting.js" as PromptFormatting

PanelWindow {
    id: root

    required property var modelData
    screen: modelData

    readonly property bool isTargetScreen: Compositor.focusedMonitor.length > 0
        ? modelData.name === Compositor.focusedMonitor
        : (Quickshell.screens.length > 0 && modelData === Quickshell.screens[0])
    readonly property bool active: ShellState.promptOpen && isTargetScreen

    anchors {
        top: true
        left: true
        right: true
        bottom: true
    }

    visible: !ShellState.pickingFiles && (active || card.opacity > 0.01)
    exclusionMode: ExclusionMode.Ignore
    color: "transparent"

    readonly property bool showing: active && !ShellState.pickingFiles

    property int openedWorkspaceId: 0
    property int observedWorkspaceId: 0
    property bool suppressWorkspaceGuard: false
    property bool _reopenAfterAuth: false
    property string hoveredLinkUrl: ""

    Connections {
        target: Compositor
        function onFocusedWorkspaceIdChanged() {
            if (root.showing)
                root.observedWorkspaceId = Compositor.focusedWorkspaceId;
        }
    }

    Connections {
        target: Agent
        function onAuthStarted() {
            if (root.showing) {
                root._reopenAfterAuth = true;
                root.suppressWorkspaceGuard = true;
                ShellState.setPromptOpen(false);
            }
        }
        function onAuthFinished(ok) {
            if (root._reopenAfterAuth) {
                root._reopenAfterAuth = false;
                ShellState.setPromptOpen(true);
            }
        }
        function onConnectedChanged() {
            if (!Agent.connected)
                root._reopenAfterAuth = false;
        }
        function onBusyChanged() {
            if (!Agent.busy && !Agent.authenticating)
                root._reopenAfterAuth = false;
        }
    }

    WlrLayershell.namespace: "shell-prompt"
    WlrLayershell.layer: WlrLayer.Overlay
    WlrLayershell.keyboardFocus: showing
        ? WlrKeyboardFocus.Exclusive
        : WlrKeyboardFocus.None

    function focusPromptLater(): void {
        Qt.callLater(() => {
            if (root.showing)
                promptInput.forceActiveFocus();
        });
    }

    onShowingChanged: {
        if (showing) {
            openedWorkspaceId = Compositor.focusedWorkspaceId;
            observedWorkspaceId = Compositor.focusedWorkspaceId;
            suppressWorkspaceGuard = false;
            hoveredLinkUrl = "";
            promptInput.text = Agent.draftText;
            focusPromptLater();
        } else {
            hoveredLinkUrl = "";
            if (!suppressWorkspaceGuard && openedWorkspaceId > 0 && observedWorkspaceId > 0 && observedWorkspaceId !== openedWorkspaceId) {
                Compositor.guardDismissWorkspace(openedWorkspaceId, observedWorkspaceId);
            }
            suppressWorkspaceGuard = false;
        }
    }

    function submitPrompt(): void {
        if (Agent.busy)
            return;
        const text = promptInput.text.trim();
        if (text.length === 0 && Agent.attachments.length === 0)
            return;
        if (Agent.sendPrompt(text)) {
            Agent.draftText = "";
            promptInput.text = "";
        }
    }

    function fileBasename(path: string): string {
        if (!path)
            return "";
        const parts = path.split("/");
        return parts[parts.length - 1] || path;
    }

    function parseJsonArray(raw: string): var {
        if (!raw)
            return [];
        try {
            const parsed = JSON.parse(raw);
            return Array.isArray(parsed) ? parsed : [];
        } catch (e) {
            return [];
        }
    }

    FocusScope {
        anchors.fill: parent
        focus: root.showing

        Keys.onEscapePressed: ShellState.setPromptOpen(false)

        MouseArea {
            anchors.fill: parent
            enabled: root.showing
            onClicked: ShellState.setPromptOpen(false)
        }

        Surface {
            id: card

            readonly property int topOffset: Math.round(parent.height * 0.12)
            readonly property int maxCardHeight: Math.max(180, parent.height - topOffset - Theme.spaceLg)

            overlay: true
            surfaceRadius: Theme.radiusLg
            border.color: dropArea.containsDrag ? Theme.accent : Theme.surfaceOverlayBorder

            width: Math.min(680, parent.width - Theme.spaceLg * 2)
            height: Math.min(maxCardHeight, contentCol.implicitHeight + Theme.spaceLg * 2)

            anchors {
                horizontalCenter: parent.horizontalCenter
                top: parent.top
                topMargin: topOffset + (root.active ? 0 : -10)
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

                onEntered: drag => {
                    if (!drag.hasUrls) {
                        drag.accepted = false;
                        return;
                    }
                    let hasImage = false;
                    for (let i = 0; i < drag.urls.length; i++) {
                        if (Agent.isImagePath(Agent.normalizePath(String(drag.urls[i])))) {
                            hasImage = true;
                            break;
                        }
                    }
                    drag.accepted = hasImage;
                }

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
                    margins: Theme.spaceLg
                }
                spacing: Theme.spaceMd

                // 1. Progressive-disclosure conversation history (backed by ListModel)
                ListView {
                    id: messageList
                    property bool pinnedToBottom: true

                    readonly property real chromeHeight: (Theme.spaceLg * 2)
                        + Math.max(inputRow.implicitHeight, inputRow.Layout.preferredHeight)
                        + (attachmentsFlow.visible ? attachmentsFlow.implicitHeight + contentCol.spacing : 0)
                        + (permissionCard.visible ? permissionCard.implicitHeight + contentCol.spacing : 0)
                        + (authCard.visible ? authCard.implicitHeight + contentCol.spacing : 0)
                        + (authBanner.visible ? authBanner.implicitHeight + contentCol.spacing : 0)
                        + (errorBanner.visible ? errorBanner.implicitHeight + contentCol.spacing : 0)
                        + (footerRow.visible ? footerRow.implicitHeight + contentCol.spacing * 2 + 1 : 0)
                        + contentCol.spacing * 2 + 1

                    Layout.fillWidth: true
                    Layout.preferredHeight: Math.min(contentHeight, Math.max(0, card.maxCardHeight - chromeHeight))
                    visible: Agent.messages.count > 0
                    clip: true
                    spacing: Theme.spaceMd
                    model: Agent.messages

                    onContentYChanged: {
                        if (dragging || flicking || !atYEnd)
                            pinnedToBottom = atYEnd;
                    }
                    onMovementEnded: pinnedToBottom = atYEnd
                    onCountChanged: {
                        pinnedToBottom = true;
                        Qt.callLater(() => {
                            if (contentHeight > height)
                                positionViewAtEnd();
                        });
                    }
                    onContentHeightChanged: {
                        if (pinnedToBottom && contentHeight > height)
                            positionViewAtEnd();
                    }

                    delegate: Item {
                        id: msgItem
                        required property string role
                        required property string text
                        required property string imagesJson
                        required property string toolsJson

                        property bool toolsExpanded: false
                        readonly property var toolsList: root.parseJsonArray(toolsJson)
                        readonly property var imagesList: root.parseJsonArray(imagesJson)
                        readonly property bool hasRunningTool: {
                            for (let i = 0; i < toolsList.length; i++) {
                                if (toolsList[i].status !== "completed")
                                    return true;
                            }
                            return false;
                        }

                        width: ListView.view ? ListView.view.width : 0
                        implicitHeight: msgCard.implicitHeight

                        Rectangle {
                            id: msgCard
                            width: parent.width
                            implicitHeight: msgCol.implicitHeight + (role === "assistant" ? Theme.spaceXs * 2 : Theme.spaceMd * 2)
                            radius: Theme.radiusMd
                            color: {
                                if (role === "user")
                                    return Theme.surfaceOverlayInner;
                                if (role === "system")
                                    return Theme.accentSoft;
                                return "transparent";
                            }
                            border.width: role === "assistant" ? 0 : 1
                            border.color: role === "system" ? Theme.warning : Theme.surfaceOverlayBorder

                            Rectangle {
                                visible: msgItem.role === "assistant"
                                width: 2
                                radius: 1
                                color: Theme.accent
                                opacity: 0.65
                                anchors {
                                    top: parent.top
                                    bottom: parent.bottom
                                    left: parent.left
                                    topMargin: Theme.spaceXs
                                    bottomMargin: Theme.spaceXs
                                }
                            }

                            ColumnLayout {
                                id: msgCol
                                anchors {
                                    top: parent.top
                                    left: parent.left
                                    right: parent.right
                                    topMargin: msgItem.role === "assistant" ? Theme.spaceXs : Theme.spaceMd
                                    bottomMargin: msgItem.role === "assistant" ? Theme.spaceXs : Theme.spaceMd
                                    leftMargin: msgItem.role === "assistant" ? Theme.spaceMd : Theme.spaceMd
                                    rightMargin: msgItem.role === "assistant" ? Theme.spaceXs : Theme.spaceMd
                                }
                                spacing: Theme.spaceSm

                                Text {
                                    text: msgItem.role === "assistant"
                                        ? "knit"
                                        : (msgItem.role === "system" ? "SYSTEM" : "YOU")
                                    font.family: msgItem.role === "assistant" ? Theme.fontSerif : Theme.fontMono
                                    font.italic: msgItem.role === "assistant"
                                    font.pixelSize: msgItem.role === "assistant" ? Theme.textSm : Theme.text2xs
                                    font.letterSpacing: msgItem.role === "assistant" ? 0 : 1.0
                                    color: {
                                        if (msgItem.role === "assistant")
                                            return Theme.accent;
                                        if (msgItem.role === "system")
                                            return Theme.warning;
                                        return Theme.inkMuted;
                                    }
                                }

                                Item {
                                    Layout.fillWidth: true
                                    implicitHeight: toolsToggleRow.implicitHeight
                                    visible: toolsList.length > 0

                                    RowLayout {
                                        id: toolsToggleRow
                                        spacing: Theme.spaceXs

                                        Rectangle {
                                            Layout.preferredWidth: 5
                                            Layout.preferredHeight: 5
                                            radius: 2.5
                                            color: msgItem.hasRunningTool ? Theme.accent : Theme.inkMuted
                                        }

                                        Text {
                                            text: (toolsList.length === 1 ? "1 step" : (toolsList.length + " steps"))
                                                + (msgItem.toolsExpanded ? " ▾" : " ▸")
                                            font.family: Theme.fontMono
                                            font.pixelSize: Theme.text2xs
                                            color: toolsToggleMouse.containsMouse ? Theme.inkSecondary : Theme.inkMuted
                                        }
                                    }

                                    MouseArea {
                                        id: toolsToggleMouse
                                        anchors.fill: toolsToggleRow
                                        anchors.margins: -3
                                        hoverEnabled: true
                                        cursorShape: Qt.PointingHandCursor
                                        onClicked: msgItem.toolsExpanded = !msgItem.toolsExpanded
                                    }
                                }

                                Flow {
                                    Layout.fillWidth: true
                                    spacing: Theme.spaceXs
                                    visible: toolsList.length > 0 && msgItem.toolsExpanded

                                    Repeater {
                                        model: toolsList

                                        delegate: Rectangle {
                                            required property var modelData

                                            implicitWidth: Math.min(toolRow.implicitWidth + 14, msgCol.width)
                                            implicitHeight: 22
                                            radius: Theme.radiusXs
                                            color: Theme.surfaceOverlayInner
                                            border.width: 1
                                            border.color: Theme.surfaceOverlayBorder

                                            RowLayout {
                                                id: toolRow
                                                anchors.centerIn: parent
                                                spacing: Theme.spaceXs

                                                Rectangle {
                                                    Layout.preferredWidth: 5
                                                    Layout.preferredHeight: 5
                                                    radius: 2.5
                                                    color: modelData.status === "completed" ? Theme.inkMuted : Theme.accent
                                                }

                                                Text {
                                                    Layout.maximumWidth: Math.max(80, msgCol.width - 28)
                                                    text: modelData.title || "Tool"
                                                    font.family: Theme.fontMono
                                                    font.pixelSize: Theme.text2xs
                                                    color: Theme.inkSecondary
                                                    elide: Text.ElideRight
                                                }
                                            }
                                        }
                                    }
                                }

                                Flow {
                                    Layout.fillWidth: true
                                    spacing: Theme.spaceXs
                                    visible: imagesList.length > 0

                                    Repeater {
                                        model: imagesList

                                        delegate: Rectangle {
                                            required property var modelData
                                            width: 52
                                            height: 52
                                            radius: Theme.radiusSm
                                            color: Theme.surfaceOverlayInner
                                            clip: true
                                            border.width: 1
                                            border.color: Theme.surfaceOverlayBorder

                                            Image {
                                                anchors.fill: parent
                                                source: Agent.fileUrl(String(modelData))
                                                fillMode: Image.PreserveAspectCrop
                                                asynchronous: true
                                            }
                                        }
                                    }
                                }

                                Text {
                                    id: msgText
                                    Layout.fillWidth: true
                                    visible: msgItem.text.length > 0
                                    text: msgItem.role === "assistant"
                                        ? PromptFormatting.formatAssistantText(msgItem.text, Theme.accent)
                                        : msgItem.text
                                    textFormat: msgItem.role === "assistant" ? Text.MarkdownText : Text.PlainText
                                    wrapMode: Text.Wrap
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textMd
                                    lineHeight: msgItem.role === "assistant" ? 1.5 : 1.45
                                    color: msgItem.role === "system" ? Theme.warning : Theme.inkPrimary
                                    linkColor: Theme.accent
                                    palette.link: Theme.accent
                                    palette.linkVisited: Theme.accent
                                    onHoveredLinkChanged: root.hoveredLinkUrl = hoveredLink
                                    onVisibleChanged: {
                                        if (!visible && hoveredLink.length > 0 && root.hoveredLinkUrl === hoveredLink)
                                            root.hoveredLinkUrl = "";
                                    }
                                    Component.onDestruction: {
                                        if (hoveredLink.length > 0 && root.hoveredLinkUrl === hoveredLink)
                                            root.hoveredLinkUrl = "";
                                    }
                                    onLinkActivated: url => {
                                        root.suppressWorkspaceGuard = true;
                                        ShellState.setPromptOpen(false);
                                        Qt.openUrlExternally(url);
                                    }

                                    HoverHandler {
                                        cursorShape: msgText.hoveredLink.length > 0 ? Qt.PointingHandCursor : Qt.ArrowCursor
                                    }
                                }
                            }
                        }
                    }
                }

                Divider {
                    Layout.fillWidth: true
                    visible: Agent.messages.count > 0
                }

                // 2. Frosted interactive permission card
                Rectangle {
                    id: permissionCard
                    Layout.fillWidth: true
                    visible: Agent.pendingPermission !== null
                    implicitHeight: permCol.implicitHeight + Theme.spaceMd * 2
                    radius: Theme.radiusMd
                    color: Theme.surfaceOverlayInner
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

                        RowLayout {
                            Layout.fillWidth: true
                            spacing: Theme.spaceSm

                            Text {
                                text: "APPROVAL NEEDED"
                                font.family: Theme.fontMono
                                font.pixelSize: Theme.text2xs
                                font.letterSpacing: 1.4
                                color: Theme.accent
                            }

                            Rectangle {
                                readonly property string toolKind: String(Agent.pendingPermission?.toolCall?.kind || "").trim().toUpperCase()
                                visible: toolKind.length > 0
                                implicitWidth: kindLabel.implicitWidth + 10
                                implicitHeight: 16
                                radius: Theme.radiusXs
                                color: Theme.accentSoft
                                border.width: 1
                                border.color: Theme.surfaceOverlayBorder

                                Text {
                                    id: kindLabel
                                    anchors.centerIn: parent
                                    text: parent.toolKind
                                    font.family: Theme.fontMono
                                    font.pixelSize: Theme.text2xs
                                    color: Theme.accent
                                }
                            }

                            Item { Layout.fillWidth: true }
                        }

                        Text {
                            Layout.fillWidth: true
                            text: Agent.pendingPermission?.toolCall?.title || "Allow requested action?"
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textSm
                            color: Theme.inkPrimary
                            wrapMode: Text.Wrap
                        }

                        Flickable {
                            id: locFlick
                            property string lastRequestId: ""
                            Layout.fillWidth: true
                            Layout.preferredHeight: Math.min(locText.implicitHeight, 84)
                            visible: locText.locationText.length > 0
                            clip: true
                            contentWidth: width
                            contentHeight: locText.implicitHeight
                            flickableDirection: Flickable.VerticalFlick
                            boundsBehavior: Flickable.StopAtBounds
                            onContentHeightChanged: {
                                if (contentHeight <= height)
                                    contentY = 0;
                            }

                            Connections {
                                target: Agent
                                function onPendingPermissionChanged() {
                                    const nextId = String(Agent.pendingPermission?.requestId || "");
                                    if (nextId !== locFlick.lastRequestId) {
                                        locFlick.lastRequestId = nextId;
                                        locFlick.contentY = 0;
                                    }
                                }
                            }

                            Text {
                                id: locText
                                readonly property string locationText: {
                                    const locs = Agent.pendingPermission?.toolCall?.locations;
                                    if (!Array.isArray(locs) || locs.length === 0)
                                        return "";
                                    return locs.map(l => {
                                        if (!l || !l.path)
                                            return "";
                                        return l.line > 0 ? (l.path + ":" + l.line) : String(l.path);
                                    }).filter(Boolean).join("\n");
                                }
                                onLocationTextChanged: locFlick.contentY = 0
                                width: parent.width
                                text: locationText
                                font.family: Theme.fontMono
                                font.pixelSize: Theme.text2xs
                                color: Theme.inkMuted
                                wrapMode: Text.WrapAnywhere
                            }
                        }

                        Flow {
                            Layout.fillWidth: true
                            spacing: Theme.spaceXs

                            Repeater {
                                model: Agent.pendingPermission?.options ?? []

                                delegate: Rectangle {
                                    required property var modelData
                                    readonly property bool isAllow: String(modelData.kind || modelData.optionId || "").toLowerCase().indexOf("allow") !== -1

                                    implicitWidth: Math.min(optLabel.implicitWidth + 18, permCol.width)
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
                                        width: Math.min(implicitWidth, Math.max(0, parent.width - 12))
                                        horizontalAlignment: Text.AlignHCenter
                                        elide: Text.ElideRight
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
                                        onClicked: {
                                            if (!Agent.pendingPermission)
                                                return;
                                            Agent.respondPermission(
                                                Agent.pendingPermission.requestId,
                                                modelData.optionId,
                                                false
                                            );
                                        }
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
                                    onClicked: {
                                        if (!Agent.pendingPermission)
                                            return;
                                        Agent.respondPermission(
                                            Agent.pendingPermission.requestId,
                                            "",
                                            true
                                        );
                                    }
                                }
                            }
                        }
                    }
                }

                // 2a. Interactive sign-in confirmation card
                Rectangle {
                    id: authCard
                    Layout.fillWidth: true
                    visible: Agent.pendingAuth !== null
                    implicitHeight: authCol.implicitHeight + Theme.spaceMd * 2
                    radius: Theme.radiusMd
                    color: Theme.surfaceOverlayInner
                    border.width: 1
                    border.color: Theme.accent

                    ColumnLayout {
                        id: authCol
                        anchors {
                            top: parent.top
                            left: parent.left
                            right: parent.right
                            margins: Theme.spaceMd
                        }
                        spacing: Theme.spaceSm

                        Text {
                            text: "SIGN IN REQUIRED"
                            font.family: Theme.fontMono
                            font.pixelSize: Theme.text2xs
                            font.letterSpacing: 1.4
                            color: Theme.accent
                        }

                        Text {
                            Layout.fillWidth: true
                            text: (Agent.pendingAuth?.agentName || "knit") + " needs you to sign in before continuing."
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textSm
                            color: Theme.inkPrimary
                            wrapMode: Text.Wrap
                        }

                        Flow {
                            Layout.fillWidth: true
                            spacing: Theme.spaceXs

                            Repeater {
                                model: Agent.pendingAuth?.methods ?? []

                                delegate: Rectangle {
                                    required property var modelData
                                    required property int index
                                    readonly property bool isPrimary: index === 0

                                    implicitWidth: Math.min(authOptLabel.implicitWidth + 18, authCol.width)
                                    implicitHeight: 28
                                    radius: Theme.radiusSm
                                    color: isPrimary
                                        ? (authOptMouse.containsMouse ? Theme.surfaceActive : Theme.accentSoft)
                                        : (authOptMouse.containsMouse ? Theme.surfaceActive : "transparent")
                                    border.width: 1
                                    border.color: isPrimary ? Theme.accent : Theme.dividerColor

                                    Text {
                                        id: authOptLabel
                                        anchors.centerIn: parent
                                        width: Math.min(implicitWidth, Math.max(0, parent.width - 12))
                                        horizontalAlignment: Text.AlignHCenter
                                        elide: Text.ElideRight
                                        text: modelData.name || modelData.id
                                        font.family: Theme.fontSans
                                        font.pixelSize: Theme.textXs
                                        font.weight: isPrimary ? Font.Medium : Font.Normal
                                        color: isPrimary ? Theme.accent : Theme.inkSecondary
                                    }

                                    MouseArea {
                                        id: authOptMouse
                                        anchors.fill: parent
                                        hoverEnabled: true
                                        cursorShape: Qt.PointingHandCursor
                                        onClicked: {
                                            if (!Agent.pendingAuth)
                                                return;
                                            Agent.respondAuth(
                                                Agent.pendingAuth.requestId,
                                                modelData.id,
                                                false
                                            );
                                        }
                                    }
                                }
                            }

                            Rectangle {
                                implicitWidth: authCancelLabel.implicitWidth + 18
                                implicitHeight: 28
                                radius: Theme.radiusSm
                                color: authCancelMouse.containsMouse ? Theme.surfaceActive : "transparent"
                                border.width: 1
                                border.color: Theme.dividerColor

                                Text {
                                    id: authCancelLabel
                                    anchors.centerIn: parent
                                    text: "Cancel"
                                    font.family: Theme.fontSans
                                    font.pixelSize: Theme.textXs
                                    color: Theme.inkMuted
                                }

                                MouseArea {
                                    id: authCancelMouse
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: {
                                        if (!Agent.pendingAuth)
                                            return;
                                        Agent.respondAuth(
                                            Agent.pendingAuth.requestId,
                                            "",
                                            true
                                        );
                                    }
                                }
                            }
                        }
                    }
                }

                // 2b. Active browser sign-in status banner
                Rectangle {
                    id: authBanner
                    Layout.fillWidth: true
                    visible: Agent.authenticating && Agent.authMessage.length > 0
                    implicitHeight: authBannerRow.implicitHeight + Theme.spaceSm * 2
                    radius: Theme.radiusMd
                    color: Theme.surfaceOverlayInner
                    border.width: 1
                    border.color: Theme.accent

                    RowLayout {
                        id: authBannerRow
                        anchors {
                            top: parent.top
                            left: parent.left
                            right: parent.right
                            margins: Theme.spaceSm
                        }
                        spacing: Theme.spaceSm

                        Rectangle {
                            Layout.preferredWidth: 7
                            Layout.preferredHeight: 7
                            radius: 3.5
                            color: Theme.accent
                        }

                        Text {
                            Layout.fillWidth: true
                            text: Agent.authMessage
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textSm
                            color: Theme.inkPrimary
                            wrapMode: Text.Wrap
                        }
                    }
                }

                // 3. Quiet error banner
                Text {
                    id: errorBanner
                    Layout.fillWidth: true
                    visible: Agent.lastError.length > 0
                    text: Agent.lastError
                    font.family: Theme.fontMono
                    font.pixelSize: Theme.textXs
                    color: Theme.warning
                    wrapMode: Text.Wrap
                }

                // 4. Attached image preview chips
                Flow {
                    id: attachmentsFlow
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

                            RowLayout {
                                id: chipRow
                                anchors.centerIn: parent
                                spacing: Theme.spaceXs

                                Rectangle {
                                    Layout.preferredWidth: 24
                                    Layout.preferredHeight: 24
                                    radius: Theme.radiusXs
                                    clip: true
                                    color: Theme.surfaceActive

                                    Image {
                                        anchors.fill: parent
                                        source: Agent.fileUrl(String(modelData))
                                        fillMode: Image.PreserveAspectCrop
                                        asynchronous: true
                                    }
                                }

                                Text {
                                    Layout.maximumWidth: 140
                                    text: root.fileBasename(String(modelData))
                                    font.family: Theme.fontMono
                                    font.pixelSize: Theme.textXs
                                    color: Theme.inkSecondary
                                    elide: Text.ElideMiddle
                                }

                                Text {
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

                // 5. Spotlight-sized input row
                RowLayout {
                    id: inputRow
                    Layout.fillWidth: true
                    Layout.preferredHeight: 40
                    spacing: Theme.spaceMd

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
                            readOnly: Agent.busy

                            onTextEdited: Agent.draftText = text

                            Keys.onReturnPressed: root.submitPrompt()
                            Keys.onEnterPressed: root.submitPrompt()
                            Keys.onEscapePressed: ShellState.setPromptOpen(false)
                            Keys.onPressed: event => {
                                if ((event.modifiers & Qt.ControlModifier) && event.key === Qt.Key_V) {
                                    event.accepted = true;
                                    if (!Agent.busy) {
                                        Agent.pasteClipboardImage(() => {
                                            if (root.active && !Agent.busy) {
                                                promptInput.paste();
                                                Agent.draftText = promptInput.text;
                                            }
                                        });
                                    }
                                }
                            }
                        }
                    }

                    Rectangle {
                        implicitWidth: attachLabel.implicitWidth + 16
                        implicitHeight: 28
                        radius: Theme.radiusSm
                        color: attachMouse.containsMouse ? Theme.surfaceHover : Theme.surfaceOverlayInner
                        border.width: 1
                        border.color: Theme.surfaceOverlayBorder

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
                            onClicked: ShellState.openImagePicker()
                        }
                    }

                    Rectangle {
                        visible: Agent.busy
                        implicitWidth: stopLabel.implicitWidth + 18
                        implicitHeight: 28
                        radius: Theme.radiusSm
                        color: stopMouse.containsMouse ? Theme.surfaceActive : Theme.surfaceOverlayInner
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
                        readonly property bool canSend: promptInput.text.trim().length > 0 || Agent.attachments.length > 0
                        visible: !Agent.busy
                        implicitWidth: sendLabel.implicitWidth + 18
                        implicitHeight: 28
                        radius: Theme.radiusSm
                        color: canSend
                            ? Theme.accent
                            : Theme.surfaceOverlayInner
                        opacity: canSend ? (sendMouse.containsMouse ? 0.9 : 1.0) : 0.75
                        border.width: canSend ? 0 : 1
                        border.color: Theme.surfaceOverlayBorder

                        Text {
                            id: sendLabel
                            anchors.centerIn: parent
                            text: "Send"
                            font.family: Theme.fontSans
                            font.pixelSize: Theme.textXs
                            font.weight: Font.Medium
                            color: parent.canSend ? Theme.inkOnAccent : Theme.inkMuted
                        }

                        MouseArea {
                            id: sendMouse
                            anchors.fill: parent
                            enabled: parent.canSend
                            hoverEnabled: true
                            cursorShape: parent.canSend ? Qt.PointingHandCursor : Qt.ArrowCursor
                            onClicked: root.submitPrompt()
                        }
                    }
                }

                // 6. Quiet utility footer
                Divider {
                    Layout.fillWidth: true
                    visible: footerRow.visible
                }

                RowLayout {
                    id: footerRow
                    Layout.fillWidth: true
                    spacing: Theme.spaceSm
                    visible: Agent.messages.count > 0 || Agent.busy || Theme.previewing || !Agent.connected

                    Text {
                        Layout.fillWidth: true
                        elide: Text.ElideRight
                        text: {
                            if (Agent.busy)
                                return Agent.statusText || "Working…";
                            if (!Agent.connected)
                                return "daemon offline · start with knit run";
                            if (root.hoveredLinkUrl.length > 0)
                                return root.hoveredLinkUrl;
                            return Agent.agentName || "knit";
                        }
                        font.family: Theme.fontMono
                        font.pixelSize: Theme.text2xs
                        color: {
                            if (!Agent.connected)
                                return Theme.warning;
                            if (!Agent.busy && root.hoveredLinkUrl.length > 0)
                                return Theme.accent;
                            return Theme.inkMuted;
                        }
                    }

                    Text {
                        visible: !Agent.busy && Theme.previewing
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
                        visible: !Agent.busy && Theme.previewing
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        visible: !Agent.busy && Theme.previewing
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
                        visible: !Agent.busy && Theme.previewing && Agent.messages.count > 0
                        text: "·"
                        font.pixelSize: Theme.textXs
                        color: Theme.inkMuted
                    }

                    Text {
                        visible: Agent.messages.count > 0 && !Agent.busy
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
