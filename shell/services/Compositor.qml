pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Hyprland

// Compositor-agnostic interface; swap this file to target another compositor (e.g. Niri).
Singleton {
    id: root

    readonly property string backend: "hyprland"
    readonly property int minWorkspaces: 5

    readonly property int focusedWorkspaceId: Hyprland.focusedWorkspace?.id ?? 1
    readonly property string focusedMonitor: Hyprland.focusedMonitor?.name ?? ""

    property int _guardFromWs: 0
    property int _guardTargetWs: 0

    Timer {
        id: workspaceGuardTimer
        interval: 350
        repeat: false
        onTriggered: {
            root._guardFromWs = 0;
            root._guardTargetWs = 0;
        }
    }

    function guardDismissWorkspace(fromWs: int, targetWs: int): void {
        if (fromWs <= 0 || targetWs <= 0 || fromWs === targetWs) {
            _guardFromWs = 0;
            _guardTargetWs = 0;
            workspaceGuardTimer.stop();
            return;
        }
        _guardFromWs = fromWs;
        _guardTargetWs = targetWs;
        workspaceGuardTimer.restart();
    }

    onFocusedWorkspaceIdChanged: {
        if (_guardTargetWs <= 0)
            return;
        if (focusedWorkspaceId === _guardFromWs) {
            const target = _guardTargetWs;
            _guardFromWs = 0;
            _guardTargetWs = 0;
            workspaceGuardTimer.stop();
            Qt.callLater(() => root.focusWorkspace(target));
        } else if (focusedWorkspaceId !== _guardTargetWs) {
            _guardFromWs = 0;
            _guardTargetWs = 0;
            workspaceGuardTimer.stop();
        }
    }

    function formatAppName(raw: string): string {
        if (!raw)
            return "";
        const trimmed = raw.trim();
        const base = trimmed.includes(".") ? trimmed.split(".").pop() : trimmed;
        return base.replace(/-browser$/i, "").toLowerCase();
    }

    readonly property string activeTitle: Hyprland.activeToplevel?.title ?? ""
    readonly property string activeApp: {
        const ipc = Hyprland.activeToplevel?.lastIpcObject;
        return formatAppName(ipc?.class ?? ipc?.initialClass ?? "");
    }

    readonly property var workspaces: {
        const raw = Hyprland.workspaces?.values ?? [];
        const occupiedMap = {};
        const extraIds = [];

        for (let i = 0; i < raw.length; i++) {
            const ws = raw[i];
            if (!ws || ws.id <= 0)
                continue;
            occupiedMap[ws.id] = ws;
            if (ws.id > minWorkspaces)
                extraIds.push(ws.id);
        }
        extraIds.sort((a, b) => a - b);

        const ids = [];
        for (let id = 1; id <= minWorkspaces; id++)
            ids.push(id);
        for (let i = 0; i < extraIds.length; i++)
            ids.push(extraIds[i]);

        const result = [];
        for (let i = 0; i < ids.length; i++) {
            const id = ids[i];
            const existing = occupiedMap[id];
            result.push({
                id: id,
                name: existing?.name ?? String(id),
                focused: id === focusedWorkspaceId,
                occupied: existing !== undefined
            });
        }
        return result;
    }

    readonly property var toplevels: {
        const raw = Hyprland.toplevels?.values ?? [];
        const items = [];
        for (let i = 0; i < raw.length; i++) {
            const win = raw[i];
            if (!win)
                continue;
            const ipc = win.lastIpcObject;
            items.push({
                address: win.address ?? "",
                title: win.title ?? "",
                app: formatAppName(ipc?.class ?? ipc?.initialClass ?? ""),
                workspaceId: win.workspace?.id ?? 0,
                active: win.activated ?? false
            });
        }
        items.sort((a, b) => a.workspaceId - b.workspaceId);
        return items;
    }

    // Hyprland Lua config mode (`configType = "lua"`) evaluates IPC dispatch args as Lua.
    function focusWorkspace(id: int): void {
        Hyprland.dispatch("hl.dsp.focus({ workspace = " + id + " })");
    }

    function stepWorkspace(delta: int): void {
        const target = delta > 0 ? "e+1" : "e-1";
        Hyprland.dispatch("hl.dsp.focus({ workspace = \"" + target + "\" })");
    }

    function focusWindow(address: string): void {
        if (!address)
            return;
        const normalized = address.startsWith("0x") ? address : "0x" + address;
        Hyprland.dispatch("hl.dsp.focus({ window = \"address:" + normalized + "\" })");
    }

    function refresh(): void {
        Hyprland.refreshWorkspaces();
        Hyprland.refreshToplevels();
    }
}
