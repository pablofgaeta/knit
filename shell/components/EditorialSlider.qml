import QtQuick
import "../theme"

Item {
    id: root

    property real value: 0.0
    property bool dimmed: false
    signal moved(real newValue)

    implicitHeight: 22
    implicitWidth: 200

    readonly property real clamped: Math.max(0.0, Math.min(1.0, value))

    Rectangle {
        id: track
        anchors.verticalCenter: parent.verticalCenter
        anchors.left: parent.left
        anchors.right: parent.right
        height: 3
        radius: 1.5
        color: Theme.surfaceActive

        Rectangle {
            anchors.left: parent.left
            anchors.top: parent.top
            anchors.bottom: parent.bottom
            width: parent.width * root.clamped
            radius: parent.radius
            color: root.dimmed ? Theme.inkMuted : Theme.accent

            Behavior on color {
                ColorAnimation { duration: Theme.animFast }
            }
        }
    }

    Rectangle {
        id: thumb
        width: dragArea.pressed ? 13 : (dragArea.containsMouse ? 11 : 9)
        height: width
        radius: width / 2
        anchors.verticalCenter: track.verticalCenter
        x: Math.max(0, Math.min(root.width - width, root.width * root.clamped - width / 2))
        color: root.dimmed ? Theme.inkMuted : Theme.inkPrimary
        border.width: 1
        border.color: Theme.dividerColor

        Behavior on width {
            NumberAnimation { duration: Theme.animFast; easing.type: Easing.OutCubic }
        }
    }

    MouseArea {
        id: dragArea
        anchors.fill: parent
        hoverEnabled: true
        preventStealing: true
        cursorShape: Qt.PointingHandCursor

        function updateFromX(mouseX: real): void {
            const ratio = Math.max(0.0, Math.min(1.0, mouseX / Math.max(1, width)));
            root.moved(ratio);
        }

        onPressed: mouse => updateFromX(mouse.x)
        onPositionChanged: mouse => {
            if (pressed)
                updateFromX(mouse.x);
        }
    }
}
