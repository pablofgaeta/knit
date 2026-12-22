import Quickshell
import Quickshell.Io
import "../theme"
import "../services"

// External IPC surface for agents and keybindings (`knit inspect ipc <method>`).
IpcHandler {
    target: "agent"

    function state(): string {
        return JSON.stringify({
            backend: Compositor.backend,
            schemaVersion: Theme.schemaVersion,
            colorScheme: Theme.colorScheme,
            activeWallpaper: Theme.activeWallpaper,
            previewing: Theme.previewing,
            activeSnapshot: Theme.activeSnapshot,
            lastRecovery: Theme.lastRecovery,
            userWidgets: Theme.userWidgets,
            widgetRevision: Theme.widgetRevision,
            widgetStates: Theme.widgetStates,
            barVisible: ShellState.barVisible,
            drawerOpen: ShellState.drawerOpen,
            promptOpen: ShellState.promptOpen,
            agentConnected: Agent.connected,
            agentBusy: Agent.busy,
            agentCompletionState: Agent.completionState,
            agentHasUnreadCompletion: Agent.hasUnreadCompletion,
            focusedWorkspaceId: Compositor.focusedWorkspaceId,
            activeApp: Compositor.activeApp,
            activeTitle: Compositor.activeTitle,
            volumePercent: Audio.volumePercent,
            muted: Audio.muted,
            windowCount: Compositor.toplevels.length
        });
    }

    function toggleDrawer(): string {
        ShellState.toggleDrawer();
        return state();
    }

    function setDrawer(open: bool): string {
        ShellState.setDrawerOpen(open);
        return state();
    }

    function togglePrompt(): string {
        ShellState.togglePrompt();
        return state();
    }

    function setPrompt(open: bool): string {
        ShellState.setPromptOpen(open);
        return state();
    }

    function toggleBar(): string {
        ShellState.toggleBar();
        return state();
    }

    function setBarVisible(visible: bool): string {
        ShellState.setBarVisible(visible);
        return state();
    }

    function setTheme(scheme: string): string {
        if (!Theme.setColorScheme(scheme))
            return JSON.stringify({ error: "Expected light | dark" });
        return state();
    }

    function toggleTheme(): string {
        Theme.toggleColorScheme();
        return state();
    }

    function setWallpaper(scheme: string, path: string): string {
        if (!Theme.setWallpaper(scheme, path))
            return JSON.stringify({ error: "Expected scheme light | dark" });
        return state();
    }

    function reload(): void {
        Quickshell.reload(false);
    }

    function reloadOverlay(): void {
        Theme.reloadOverlay();
    }

    function reloadWidgets(): void {
        Theme.reloadOverlay();
        Theme.reloadWidgets();
    }
}
