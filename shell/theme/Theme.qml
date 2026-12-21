pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Io

Singleton {
    id: root

    readonly property string homeDir: Quickshell.env("HOME") || ""
    readonly property string dataHome: Quickshell.env("XDG_DATA_HOME") || (homeDir + "/.local/share")
    readonly property string userActiveDir: dataHome + "/knit/active"
    readonly property string defaultLightWallpaper: Quickshell.env("KNIT_LIGHT_WALLPAPER") || ""
    readonly property string defaultDarkWallpaper: Quickshell.env("KNIT_DARK_WALLPAPER") || ""

    FileView {
        id: prefsFile
        path: Quickshell.statePath("prefs.json")
        watchChanges: true
        onFileChanged: reload()
        onLoaded: root.syncSystemTheme()
        onLoadFailed: root.syncSystemTheme()
        onAdapterUpdated: writeAdapter()

        JsonAdapter {
            id: prefs
            property int schemaVersion: 1
            property string colorScheme: "dark"
            property string lightWallpaper: ""
            property string darkWallpaper: ""
            property var userWidgets: []
        }
    }

    Process {
        id: themeSync
    }

    readonly property int schemaVersion: prefs.schemaVersion
    // Universal OS polarity: "light" | "dark"
    readonly property string colorScheme: prefs.colorScheme
    readonly property var userWidgets: prefs.userWidgets ?? []

    readonly property string lightWallpaper: prefs.lightWallpaper || defaultLightWallpaper
    readonly property string darkWallpaper: prefs.darkWallpaper || defaultDarkWallpaper
    readonly property string activeWallpaper: isLight ? lightWallpaper : darkWallpaper

    readonly property bool isLight: colorScheme === "light"
    readonly property bool isDark: !isLight

    // Typography
    readonly property string fontSans: "Inter"
    readonly property string fontSerif: "IBM Plex Serif"
    readonly property string fontMono: "JetBrainsMono Nerd Font"

    readonly property int textXs: 11
    readonly property int textSm: 12
    readonly property int textMd: 13
    readonly property int textLg: 16
    readonly property int textEditorial: 20

    // Default frosted editorial theme tokens (Light & Dark)
    readonly property color surface: isLight
        ? Qt.rgba(0.95, 0.97, 1.0, 0.26)
        : Qt.rgba(0.76, 0.80, 0.88, 0.13)

    readonly property color surfaceElevated: isLight
        ? Qt.rgba(0.94, 0.97, 1.0, 0.40)
        : Qt.rgba(0.10, 0.12, 0.16, 0.58)

    readonly property color glassSheenTop: isLight
        ? Qt.rgba(1.0, 1.0, 1.0, 0.14)
        : Qt.rgba(0.90, 0.94, 1.0, 0.09)

    readonly property color surfaceHover: isLight
        ? Qt.rgba(0.08, 0.09, 0.11, 0.08)
        : Qt.rgba(0.95, 0.96, 1.0, 0.09)

    readonly property color surfaceActive: isLight
        ? Qt.rgba(0.08, 0.09, 0.11, 0.13)
        : Qt.rgba(0.95, 0.96, 1.0, 0.15)

    readonly property color hairline: isLight
        ? Qt.rgba(1.0, 1.0, 1.0, 0.34)
        : Qt.rgba(0.92, 0.95, 1.0, 0.20)

    readonly property color dividerColor: isLight
        ? Qt.rgba(0.10, 0.10, 0.12, 0.15)
        : Qt.rgba(0.94, 0.95, 0.98, 0.14)

    // Ink / text hierarchy
    readonly property color inkPrimary: isLight ? "#151517" : "#F2F0EC"
    readonly property color inkSecondary: isLight ? "#3B3A3E" : "#B8B5AF"
    readonly property color inkMuted: isLight ? "#59575C" : "#868480"

    // Accent: deep terracotta in light mode, moonlit warm sand in dark mode
    readonly property color accent: isLight ? "#8C4A2B" : "#DFC19E"
    readonly property color accentSoft: isLight
        ? Qt.rgba(0.55, 0.29, 0.17, 0.15)
        : Qt.rgba(0.87, 0.76, 0.62, 0.17)
    readonly property color warning: isLight ? "#A63D2B" : "#E08268"

    // Layout metrics aligned with Hyprland gaps_out (20px) and rounding (10px)
    readonly property int barHeight: 34
    readonly property int barMarginTop: 10
    readonly property int barMarginX: 20
    readonly property int barRadius: 10
    readonly property int barTotalHeight: barHeight + barMarginTop

    readonly property int radiusSm: 6
    readonly property int radiusMd: 10
    readonly property int radiusLg: 14

    readonly property int spaceXs: 4
    readonly property int spaceSm: 8
    readonly property int spaceMd: 12
    readonly property int spaceLg: 18

    // Motion
    readonly property int animFast: 130
    readonly property int animMedium: 220
    readonly property int animSlow: 300

    function syncSystemTheme(): void {
        themeSync.running = false;
        const cmd = ["knit", "theme", root.colorScheme];
        if (root.activeWallpaper.length > 0)
            cmd.push(root.activeWallpaper);
        themeSync.command = cmd;
        themeSync.running = true;
    }

    function setColorScheme(scheme: string): bool {
        if (scheme !== "light" && scheme !== "dark")
            return false;
        prefs.colorScheme = scheme;
        syncSystemTheme();
        return true;
    }

    function toggleColorScheme(): void {
        setColorScheme(isLight ? "dark" : "light");
    }

    function setWallpaper(scheme: string, path: string): bool {
        if (scheme === "light")
            prefs.lightWallpaper = path;
        else if (scheme === "dark")
            prefs.darkWallpaper = path;
        else
            return false;
        if (scheme === colorScheme)
            syncSystemTheme();
        return true;
    }
}
