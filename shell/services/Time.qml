pragma Singleton

import QtQuick
import Quickshell

Singleton {
    id: root

    SystemClock {
        id: clock
        precision: SystemClock.Seconds
    }

    readonly property date now: clock.date
    readonly property string timeShort: Qt.formatDateTime(now, "HH:mm")
    readonly property string timeFull: Qt.formatDateTime(now, "HH:mm:ss")
    readonly property string dateShort: Qt.formatDateTime(now, "ddd d MMM")
    readonly property string dateEditorial: Qt.formatDateTime(now, "dddd, MMMM d")
}
