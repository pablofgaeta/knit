import QtQuick
import "../theme"

Rectangle {
    property bool vertical: false

    implicitWidth: vertical ? 1 : 120
    implicitHeight: vertical ? 14 : 1
    color: Theme.dividerColor

    Behavior on color {
        ColorAnimation {
            duration: Theme.animMedium
        }
    }
}
