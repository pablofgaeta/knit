import QtQuick
import "../theme"

// Error-isolated mount point for drop-in user widgets under ~/.local/share/knit/active/widgets/.
Item {
    id: root

    required property string widgetName
    readonly property int slotId: Theme.allocWidgetSlotId()

    readonly property bool validName: /^[A-Za-z0-9._-]+$/.test(widgetName) && widgetName.indexOf("..") === -1
    readonly property string encodedActiveDir: Theme.userActiveDir.replace(/%/g, "%25").replace(/#/g, "%23").replace(/\?/g, "%3F")
    readonly property string widgetSource: validName
        ? "file://" + encodedActiveDir + "/widgets/" + widgetName + ".qml?v=" + Theme.widgetRevision
        : ""

    implicitWidth: loader.status === Loader.Ready ? Math.min(loader.implicitWidth, 240) : 0
    implicitHeight: loader.status === Loader.Ready ? Math.min(loader.implicitHeight, Theme.barHeight - 6) : 0
    clip: true
    visible: loader.status === Loader.Ready

    Component.onDestruction: {
        Theme.setWidgetSlotState(root.slotId, "", "", "");
    }

    Loader {
        id: loader
        anchors.centerIn: parent
        asynchronous: false
        source: root.widgetSource

        onLoaded: {
            if (!root.validName)
                return;
            const detail = (item && typeof item.text === "string") ? item.text : "";
            Theme.setWidgetSlotState(root.slotId, root.widgetName, "ready", detail);
        }

        onStatusChanged: {
            if (!root.validName)
                return;
            if (status === Loader.Ready) {
                const detail = (item && typeof item.text === "string") ? item.text : "";
                Theme.setWidgetSlotState(root.slotId, root.widgetName, "ready", detail);
            } else if (status === Loader.Error) {
                console.warn("knit: failed to load user widget:", root.widgetName);
                Theme.setWidgetSlotState(root.slotId, root.widgetName, "error", "");
            }
        }
    }
}
