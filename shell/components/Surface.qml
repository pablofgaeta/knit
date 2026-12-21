import QtQuick
import "../theme"

Rectangle {
    id: root

    property bool elevated: false
    property real surfaceRadius: Theme.radiusMd

    radius: surfaceRadius
    color: elevated ? Theme.surfaceElevated : Theme.surface
    border.width: 1
    border.color: Theme.hairline
    clip: true

    Behavior on color {
        ColorAnimation {
            duration: Theme.animMedium
            easing.type: Easing.OutCubic
        }
    }

    Behavior on border.color {
        ColorAnimation {
            duration: Theme.animMedium
            easing.type: Easing.OutCubic
        }
    }

    // Soft vertical frost highlight along the top half of the surface.
    Rectangle {
        anchors.fill: parent
        anchors.margins: 1
        radius: Math.max(0, root.surfaceRadius - 1)
        gradient: Gradient {
            GradientStop { position: 0.0; color: Theme.glassSheenTop }
            GradientStop { position: 0.5; color: "transparent" }
            GradientStop { position: 1.0; color: "transparent" }
        }
    }
}
