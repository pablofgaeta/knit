import QtQuick
import QtQuick.Dialogs
import Quickshell
import "./services"
import "./modules/bar"
import "./modules/drawer"
import "./modules/prompt"
import "./agent"

ShellRoot {
    FileDialog {
        id: imagePicker
        title: "Attach image"
        fileMode: FileDialog.OpenFiles
        nameFilters: ["Images (*.png *.jpg *.jpeg *.webp *.gif)"]
        onVisibleChanged: {
            if (!visible && ShellState.pickingFiles)
                ShellState.pickingFiles = false;
        }
        onAccepted: {
            for (let i = 0; i < selectedFiles.length; i++)
                Agent.addAttachment(String(selectedFiles[i]));
            ShellState.pickingFiles = false;
        }
        onRejected: {
            ShellState.pickingFiles = false;
        }
    }

    Connections {
        target: ShellState
        function onImagePickerRequested() {
            imagePicker.open();
            if (!imagePicker.visible) {
                ShellState.pickingFiles = false;
                Agent.lastError = "Could not open file picker (check xdg-desktop-portal)";
            }
        }
    }

    Variants {
        model: Quickshell.screens

        Scope {
            id: screenScope
            required property var modelData

            Bar {
                modelData: screenScope.modelData
            }

            ControlDrawer {
                modelData: screenScope.modelData
            }

            PromptBar {
                modelData: screenScope.modelData
            }
        }
    }

    AgentBridge {}
}
