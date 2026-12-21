import Quickshell
import "./modules/bar"
import "./modules/drawer"
import "./modules/prompt"
import "./agent"

ShellRoot {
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
