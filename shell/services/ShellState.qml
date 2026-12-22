pragma Singleton

import Quickshell

Singleton {
    id: root

    property bool drawerOpen: false
    property bool promptOpen: false
    property bool pickingFiles: false
    property bool barVisible: true

    signal imagePickerRequested()

    function openImagePicker(): void {
        pickingFiles = true;
        imagePickerRequested();
    }

    function toggleDrawer(): void {
        setDrawerOpen(!drawerOpen);
    }

    function setDrawerOpen(open: bool): void {
        drawerOpen = open;
        if (open)
            setPromptOpen(false);
    }

    function togglePrompt(): void {
        setPromptOpen(!promptOpen);
    }

    function setPromptOpen(open: bool): void {
        promptOpen = open;
        if (open)
            drawerOpen = false;
        else
            pickingFiles = false;
    }

    function toggleBar(): void {
        barVisible = !barVisible;
        if (!barVisible) {
            drawerOpen = false;
            setPromptOpen(false);
        }
    }

    function setBarVisible(visible: bool): void {
        barVisible = visible;
        if (!visible) {
            drawerOpen = false;
            setPromptOpen(false);
        }
    }
}
