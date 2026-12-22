import QtQuick
import "../theme"

// Error-isolated mount point for drop-in user widgets under ~/.local/share/knit/active/widgets/.
Item {
    id: root

    required property string widgetName

    readonly property bool validName: /^[A-Za-z0-9._-]+$/.test(widgetName) && widgetName.indexOf("..") === -1
    readonly property string widgetSource: validName
        ? "file://" + Theme.userActiveDir + "/widgets/" + widgetName + ".qml"
        : ""

    implicitWidth: loader.status === Loader.Ready ? Math.min(loader.implicitWidth, 240) : 0
    implicitHeight: loader.status === Loader.Ready ? Math.min(loader.implicitHeight, Theme.barHeight - 6) : 0
    clip: true
    visible: loader.status === Loader.Ready

    Loader {
        id: loader
        anchors.centerIn: parent
        asynchronous: false
        source: root.widgetSource

        onStatusChanged: {
            if (status === Loader.Error)
                console.warn("knit: failed to load user widget:", root.widgetName);
        }
    }
}
