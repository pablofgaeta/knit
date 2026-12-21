pragma Singleton

import Quickshell

Singleton {
    id: root

    property bool drawerOpen: false
    property bool barVisible: true

    function toggleDrawer(): void {
        drawerOpen = !drawerOpen;
    }

    function setDrawerOpen(open: bool): void {
        drawerOpen = open;
    }

    function toggleBar(): void {
        barVisible = !barVisible;
        if (!barVisible)
            drawerOpen = false;
    }

    function setBarVisible(visible: bool): void {
        barVisible = visible;
        if (!barVisible)
            drawerOpen = false;
    }
}
