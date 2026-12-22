pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Io

Singleton {
    id: root

    readonly property string homeDir: Quickshell.env("HOME") || ""
    readonly property string configHome: Quickshell.env("XDG_CONFIG_HOME") || (homeDir + "/.config")
    readonly property string dataHome: Quickshell.env("XDG_DATA_HOME") || (homeDir + "/.local/share")
    readonly property string stateHome: Quickshell.env("XDG_STATE_HOME") || (homeDir + "/.local/state")
    readonly property string defaultsFilePath: configHome + "/knit/defaults.json"
    readonly property string userActiveDir: dataHome + "/knit/active"
    readonly property string stateFilePath: stateHome + "/knit/state.json"
    readonly property string overlayStatusPath: stateHome + "/knit/overlay.json"
    readonly property string overlayPrefsPath: userActiveDir + "/prefs.json"
    readonly property string defaultLightWallpaper: Quickshell.env("KNIT_LIGHT_WALLPAPER") || _defaultFileLightWallpaper
    readonly property string defaultDarkWallpaper: Quickshell.env("KNIT_DARK_WALLPAPER") || _defaultFileDarkWallpaper

    // Read-only declarative defaults written by Home Manager (~/.config/knit/defaults.json).
    FileView {
        id: defaultsFile
        path: root.defaultsFilePath
        preload: true
        printErrors: false
        watchChanges: true
        onLoaded: root._parseDefaults()
        onLoadFailed: {
            root._defaultFileLightWallpaper = "";
            root._defaultFileDarkWallpaper = "";
        }
        onFileChanged: reload()
    }

    // Mutable runtime state (quick polarity & wallpaper toggles, outside snapshot history).
    FileView {
        id: stateFile
        path: root.stateFilePath
        printErrors: false
        watchChanges: true
        onFileChanged: reload()
        onLoaded: {
            root._stateReady = true;
            root.syncSystemTheme();
        }
        onLoadFailed: {
            root._stateReady = true;
            root.syncSystemTheme();
        }
        onAdapterUpdated: writeAdapter()

        JsonAdapter {
            id: state
            property int schemaVersion: 1
            property string colorScheme: "dark"
            property string lightWallpaper: ""
            property string darkWallpaper: ""
        }
    }

    // Read-only structural overlay preferences from ~/.local/share/knit/active/prefs.json.
    FileView {
        id: overlayPrefsFile
        path: root.overlayPrefsPath
        preload: true
        printErrors: false
        watchChanges: true
        onLoaded: root._parseOverlayPrefs()
        onLoadFailed: root._setUserWidgetsIfChanged([])
        onFileChanged: reload()
    }

    // Read-only overlay lifecycle status written atomically by `knit` (preview/recovery state).
    FileView {
        id: overlayStatusFile
        path: root.overlayStatusPath
        printErrors: false
        watchChanges: true
        onFileChanged: {
            root._hasDaemonOverlay = false;
            reload();
        }

        JsonAdapter {
            id: overlayStatus
            property bool previewing: false
            property string activeSnapshot: ""
            property string lastRecovery: ""
        }
    }

    Process {
        id: themeSync
    }

    property bool _stateReady: false
    property int widgetRevision: 0
    property var widgetStates: ({})
    property var _widgetSlotStates: ({})
    readonly property var _widgetSlotCounter: ({ nextId: 1 })
    property string _defaultFileLightWallpaper: ""
    property string _defaultFileDarkWallpaper: ""
    property var _userWidgets: []
    property bool _hasDaemonOverlay: false
    property bool _daemonPreviewing: false
    property string _daemonActiveSnapshot: ""
    property string _daemonLastRecovery: ""
    property string _lastSyncedScheme: ""
    property string _lastSyncedWallpaper: ""

    readonly property int schemaVersion: state.schemaVersion
    // Universal OS polarity: "light" | "dark"
    readonly property string colorScheme: state.colorScheme
    readonly property var userWidgets: root._userWidgets
    readonly property bool previewing: _hasDaemonOverlay ? _daemonPreviewing : overlayStatus.previewing
    readonly property string activeSnapshot: _hasDaemonOverlay ? _daemonActiveSnapshot : overlayStatus.activeSnapshot
    readonly property string lastRecovery: _hasDaemonOverlay ? _daemonLastRecovery : overlayStatus.lastRecovery

    readonly property string lightWallpaper: state.lightWallpaper || defaultLightWallpaper
    readonly property string darkWallpaper: state.darkWallpaper || defaultDarkWallpaper
    readonly property string activeWallpaper: isLight ? lightWallpaper : darkWallpaper

    readonly property bool isLight: colorScheme === "light"
    readonly property bool isDark: !isLight

    // Typography
    readonly property string fontSans: "Inter"
    readonly property string fontSerif: "IBM Plex Serif"
    readonly property string fontMono: "JetBrainsMono Nerd Font"

    readonly property int text2xs: 10
    readonly property int textXs: 11
    readonly property int textSm: 12
    readonly property int textMd: 13
    readonly property int textLg: 16
    readonly property int textEditorial: 20

    // Default frosted Nordic Wool theme tokens (Light & Dark)
    readonly property color surface: isLight
        ? Qt.rgba(0.96, 0.965, 0.97, 0.64)
        : Qt.rgba(0.07, 0.08, 0.11, 0.76)

    readonly property color surfaceElevated: isLight
        ? Qt.rgba(0.96, 0.965, 0.97, 0.82)
        : Qt.rgba(0.08, 0.095, 0.125, 0.86)

    // High-legibility overlay surface for reading-heavy dialogs (e.g. PromptBar)
    readonly property color surfaceOverlay: isLight
        ? Qt.rgba(0.965, 0.97, 0.98, 0.94)
        : Qt.rgba(0.085, 0.10, 0.13, 0.94)

    readonly property color surfaceOverlayInner: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.05)
        : Qt.rgba(0.93, 0.95, 0.97, 0.06)

    readonly property color surfaceOverlayBorder: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.13)
        : Qt.rgba(0.93, 0.95, 0.97, 0.14)

    readonly property color scrim: isLight
        ? Qt.rgba(0.06, 0.08, 0.11, 0.16)
        : Qt.rgba(0.02, 0.03, 0.05, 0.38)

    readonly property color inkOnAccent: isLight ? "#FFFAFA" : "#181012"

    readonly property color glassSheenTop: isLight
        ? Qt.rgba(1.0, 1.0, 1.0, 0.22)
        : Qt.rgba(0.93, 0.95, 0.98, 0.06)

    readonly property color surfaceHover: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.08)
        : Qt.rgba(0.93, 0.95, 0.98, 0.09)

    readonly property color surfaceActive: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.13)
        : Qt.rgba(0.93, 0.95, 0.98, 0.15)

    readonly property color hairline: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.14)
        : Qt.rgba(0.93, 0.95, 0.98, 0.15)

    readonly property color dividerColor: isLight
        ? Qt.rgba(0.08, 0.10, 0.13, 0.14)
        : Qt.rgba(0.93, 0.95, 0.98, 0.14)

    // Ink / text hierarchy
    readonly property color inkPrimary: isLight ? "#141A21" : "#EDF1F5"
    readonly property color inkSecondary: isLight ? "#3D4754" : "#AEB7C2"
    readonly property color inkMuted: isLight ? "#626E7D" : "#7A8594"

    // Accent: Nordic Wool crimson yarn in light mode, warm coral-crimson in dark mode
    readonly property color accent: isLight ? "#C2343D" : "#E8646A"
    readonly property color accentSoft: isLight
        ? Qt.rgba(0.76, 0.20, 0.24, 0.14)
        : Qt.rgba(0.91, 0.39, 0.42, 0.18)
    readonly property color success: isLight ? "#236B48" : "#6CC496"
    readonly property color successSoft: isLight
        ? Qt.rgba(0.14, 0.42, 0.28, 0.14)
        : Qt.rgba(0.42, 0.77, 0.59, 0.18)
    readonly property color warning: isLight ? "#945B08" : "#E6B04C"
    readonly property color warningSoft: isLight
        ? Qt.rgba(0.58, 0.36, 0.03, 0.14)
        : Qt.rgba(0.90, 0.69, 0.30, 0.18)

    // Layout metrics aligned with Hyprland gaps_out (20px) and rounding (10px)
    readonly property int barHeight: 34
    readonly property int barMarginTop: 10
    readonly property int barMarginX: 20
    readonly property int barRadius: 10
    readonly property int barTotalHeight: barHeight + barMarginTop

    readonly property int radiusXs: 4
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

    function _parseDefaults(): void {
        try {
            const raw = defaultsFile.text();
            if (!raw || raw.trim().length === 0) {
                root._defaultFileLightWallpaper = "";
                root._defaultFileDarkWallpaper = "";
                return;
            }
            const parsed = JSON.parse(raw);
            root._defaultFileLightWallpaper = (parsed && typeof parsed.lightWallpaper === "string") ? parsed.lightWallpaper : "";
            root._defaultFileDarkWallpaper = (parsed && typeof parsed.darkWallpaper === "string") ? parsed.darkWallpaper : "";
            if (root._stateReady)
                root.syncSystemTheme();
        } catch (e) {
            console.warn("knit: failed to parse defaults.json:", e);
            root._defaultFileLightWallpaper = "";
            root._defaultFileDarkWallpaper = "";
        }
    }

    function _setUserWidgetsIfChanged(next): void {
        const cur = root._userWidgets;
        if (Array.isArray(cur) && cur.length === next.length) {
            let same = true;
            for (let i = 0; i < cur.length; i++) {
                if (cur[i] !== next[i]) {
                    same = false;
                    break;
                }
            }
            if (same)
                return;
        }
        root._userWidgets = next;
    }

    function _parseOverlayPrefs(): void {
        try {
            const raw = overlayPrefsFile.text();
            if (!raw || raw.trim().length === 0) {
                root._setUserWidgetsIfChanged([]);
                return;
            }
            const parsed = JSON.parse(raw);
            if (parsed && Array.isArray(parsed.userWidgets)) {
                root._setUserWidgetsIfChanged(parsed.userWidgets.map(w => String(w)));
            } else {
                root._setUserWidgetsIfChanged([]);
            }
        } catch (e) {
            console.warn("knit: failed to parse overlay prefs.json:", e);
            root._setUserWidgetsIfChanged([]);
        }
    }

    function syncOverlayState(isPreviewing: bool, snapshot: string, recovery: string): void {
        _hasDaemonOverlay = true;
        _daemonPreviewing = isPreviewing;
        _daemonActiveSnapshot = snapshot;
        _daemonLastRecovery = recovery;
        overlayPrefsFile.reload();
        overlayStatusFile.reload();
    }

    function clearDaemonOverlay(): void {
        _hasDaemonOverlay = false;
        overlayStatusFile.reload();
    }

    function reloadOverlay(): void {
        root._hasDaemonOverlay = false;
        overlayPrefsFile.reload();
        overlayStatusFile.reload();
    }

    function reloadWidgets(): void {
        root.widgetRevision += 1;
    }

    function allocWidgetSlotId(): int {
        const id = root._widgetSlotCounter.nextId;
        root._widgetSlotCounter.nextId = id + 1;
        return id;
    }

    function setWidgetSlotState(slotId: int, name: string, status: string, detail: string): void {
        const key = String(slotId);
        const slots = Object.assign({}, root._widgetSlotStates);
        if (!status || !name) {
            delete slots[key];
        } else {
            slots[key] = { name: name, status: status, detail: detail || "" };
        }
        root._widgetSlotStates = slots;

        const merged = {};
        const keys = Object.keys(slots);
        for (let i = 0; i < keys.length; i++) {
            const entry = slots[keys[i]];
            const prev = merged[entry.name];
            if (!prev || (prev.status !== "ready" && entry.status === "ready")) {
                merged[entry.name] = { status: entry.status, detail: entry.detail };
            }
        }
        root.widgetStates = merged;
    }

    function syncSystemTheme(): void {
        if (root.colorScheme === _lastSyncedScheme && root.activeWallpaper === _lastSyncedWallpaper)
            return;
        _lastSyncedScheme = root.colorScheme;
        _lastSyncedWallpaper = root.activeWallpaper;
        themeSync.running = false;
        const cmd = ["knit", "theme", "--os-only", root.colorScheme];
        if (root.activeWallpaper.length > 0)
            cmd.push(root.activeWallpaper);
        themeSync.command = cmd;
        themeSync.running = true;
    }

    function setColorScheme(scheme: string): bool {
        if (scheme !== "light" && scheme !== "dark")
            return false;
        state.colorScheme = scheme;
        syncSystemTheme();
        return true;
    }

    function toggleColorScheme(): void {
        setColorScheme(isLight ? "dark" : "light");
    }

    function setWallpaper(scheme: string, path: string): bool {
        if (scheme === "light")
            state.lightWallpaper = path;
        else if (scheme === "dark")
            state.darkWallpaper = path;
        else
            return false;
        if (scheme === colorScheme)
            syncSystemTheme();
        return true;
    }
}
