import QtQuick
import "../theme"

// Error-isolated mount point for drop-in user widgets under ~/.local/share/knit/active/widgets/.
Item {
    id: root

    required property string widgetName

    readonly property string widgetSource: widgetName.length > 0
        ? "file://" + Theme.userActiveDir + "/widgets/" + widgetName + ".qml"
        : ""

    implicitWidth: loader.status === Loader.Ready ? loader.implicitWidth : 0
    implicitHeight: loader.status === Loader.Ready ? loader.implicitHeight : 0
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
