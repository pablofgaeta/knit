pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Io
import "../theme"

// Persistent local Unix-socket client for knit's ACP daemon (`$XDG_RUNTIME_DIR/knit/knit.sock`).
Singleton {
    id: root

    readonly property string runtimeDir: {
        const explicit = Quickshell.env("KNIT_RUNTIME_DIR");
        if (explicit && explicit.length > 0)
            return explicit;
        const xdg = Quickshell.env("XDG_RUNTIME_DIR");
        if (xdg && xdg.length > 0)
            return xdg + "/knit";
        return "/tmp/knit";
    }
    readonly property string socketPath: runtimeDir + "/knit.sock"
    readonly property bool connected: daemonSocket.connected

    property bool busy: false
    property string completionState: "" // "" | "done" | "error"
    readonly property bool hasUnreadCompletion: completionState.length > 0
    property bool authenticating: false
    property string authMessage: ""
    property string sessionId: ""
    property string agentName: ""
    property string agentVersion: ""
    property string statusText: ""
    property string lastError: ""
    property string draftText: ""
    property var pendingPermission: null
    property var pendingAuth: null
    property var attachments: []
    readonly property alias messages: messagesModel

    property bool _localPromptPending: false
    property bool _authFailed: false
    property var _clipFallback: null
    property bool _clipMatchedImage: false
    property var _clipFiles: []
    property string _overlayErr: ""

    signal authStarted()
    signal authFinished(bool ok)

    ListModel {
        id: messagesModel
    }

    Connections {
        target: ShellState
        function onPromptOpenChanged() {
            root._syncCompletionViewed();
        }
        function onPickingFilesChanged() {
            root._syncCompletionViewed();
        }
    }

    Socket {
        id: daemonSocket
        path: root.socketPath
        connected: true

        onConnectedChanged: {
            if (connected) {
                root.lastError = "";
            } else {
                root.authenticating = false;
                root.authMessage = "";
                root._authFailed = false;
                root.busy = false;
                root.completionState = "";
                root.pendingPermission = null;
                root.pendingAuth = null;
                root.statusText = "";
                root._localPromptPending = false;
                Theme.clearDaemonOverlay();
            }
        }

        parser: SplitParser {
            onRead: line => root.handleEvent(line)
        }
    }

    Timer {
        interval: 2500
        repeat: true
        running: !daemonSocket.connected
        onTriggered: {
            daemonSocket.connected = false;
            daemonSocket.connected = true;
        }
    }

    Process {
        id: overlayProc
        stderr: SplitParser {
            onRead: line => {
                const msg = line.trim();
                if (msg.length > 0)
                    root._overlayErr = msg;
            }
        }
        onExited: exitCode => {
            if (exitCode !== 0)
                root.lastError = root._overlayErr || ("overlay command failed (exit " + exitCode + ")");
            root._overlayErr = "";
            Theme.reloadOverlay();
        }
    }

    Process {
        id: clipCleanupProc
    }

    Timer {
        id: clipTimeout
        interval: 3000
        repeat: false
        onTriggered: {
            if (clipPasteProc.running)
                clipPasteProc.running = false;
        }
    }

    Process {
        id: clipPasteProc
        command: [
            "sh",
            "-c",
            "types=$(wl-paste --list-types 2>/dev/null) || exit 0; " +
            "mime=''; ext=''; " +
            "for pair in 'image/png:png' 'image/jpeg:jpg' 'image/webp:webp' 'image/gif:gif'; do " +
            "  m=${pair%:*}; e=${pair#*:}; " +
            "  if printf '%s\\n' \"$types\" | grep -qx \"$m\"; then mime=$m; ext=$e; break; fi; " +
            "done; " +
            "[ -n \"$mime\" ] || exit 0; " +
            "dir=\"${KNIT_RUNTIME_DIR:-${XDG_RUNTIME_DIR:+${XDG_RUNTIME_DIR}/knit}}\"; " +
            "dir=\"${dir:-/tmp/knit-$(id -u)}\"; mkdir -p -m 700 \"$dir\"; " +
            "f=\"$dir/clip-$(date +%s%N).$ext\"; " +
            "if wl-paste --type \"$mime\" > \"$f\" 2>/dev/null && [ -s \"$f\" ]; then printf '%s\\n' \"$f\"; else rm -f \"$f\"; fi"
        ]

        stdout: SplitParser {
            onRead: line => {
                const path = line.trim();
                if (path.length > 0) {
                    root._clipMatchedImage = true;
                    root._clipFiles = root._clipFiles.concat([path]);
                    root.addAttachment(path);
                }
            }
        }

        onExited: {
            clipTimeout.stop();
            const matched = root._clipMatchedImage;
            const fn = root._clipFallback;
            root._clipFallback = null;
            if (!matched && typeof fn === "function")
                fn();
        }
    }

    function sendCommand(obj): bool {
        if (!daemonSocket.connected)
            return false;
        daemonSocket.write(JSON.stringify(obj) + "\n");
        daemonSocket.flush();
        return true;
    }

    function sendPrompt(text: string): bool {
        const trimmed = (text || "").trim();
        const imgs = root.attachments.slice();
        if (trimmed.length === 0 && imgs.length === 0)
            return false;

        if (!daemonSocket.connected) {
            root.lastError = "Daemon offline — start knit with 'knit run'";
            return false;
        }

        root.lastError = "";
        root.completionState = "";
        root.busy = true;
        root.statusText = "Thinking…";
        root._localPromptPending = true;

        messagesModel.append({
            role: "user",
            text: trimmed,
            imagesJson: JSON.stringify(imgs),
            toolsJson: "[]"
        });
        messagesModel.append({
            role: "assistant",
            text: "",
            imagesJson: "[]",
            toolsJson: "[]"
        });

        root.sendCommand({
            type: "prompt",
            text: trimmed,
            images: imgs
        });
        return true;
    }

    function cancel(): void {
        root.sendCommand({ type: "cancel" });
    }

    function respondPermission(requestId: string, optionId: string, cancelled: bool): void {
        root.sendCommand({
            type: "permission",
            requestId: requestId || "",
            optionId: optionId || "",
            cancelled: Boolean(cancelled)
        });
        root.pendingPermission = null;
        if (root.busy)
            root.statusText = "Working…";
    }

    function respondAuth(requestId: string, methodId: string, cancelled: bool): void {
        root.sendCommand({
            type: "auth",
            requestId: requestId || "",
            methodId: methodId || "",
            cancelled: Boolean(cancelled)
        });
        if (!requestId || (root.pendingAuth && root.pendingAuth.requestId === requestId))
            root.pendingAuth = null;
        if (!cancelled && root.busy)
            root.statusText = "Opening sign-in…";
    }

    function resetSession(): void {
        if (daemonSocket.connected)
            root.sendCommand({ type: "reset" });
        messagesModel.clear();
        root.lastError = "";
        root.completionState = "";
        root.statusText = "";
        root.pendingPermission = null;
        root.pendingAuth = null;
        root._authFailed = false;
        root._localPromptPending = false;
        const stale = root._clipFiles.filter(f => root.attachments.indexOf(f) === -1);
        root._cleanupClipFiles(stale);
        root._clipFiles = root._clipFiles.filter(f => root.attachments.indexOf(f) !== -1);
    }

    function overlayAction(action: string, message: string): void {
        if (daemonSocket.connected) {
            root.sendCommand({
                type: "overlay",
                action: action,
                message: message || ""
            });
            return;
        }

        root._overlayErr = "";
        overlayProc.running = false;
        const cmd = ["knit", "user", action];
        if (action === "keep" && message && message.length > 0)
            cmd.push(message);
        overlayProc.command = cmd;
        overlayProc.running = true;
    }

    function normalizePath(raw: string): string {
        if (!raw)
            return "";
        let p = String(raw).trim();
        if (p.startsWith("file://"))
            p = p.slice(7);
        try {
            p = decodeURIComponent(p);
        } catch (e) {
            // Keep raw path if percent-decoding fails.
        }
        return p;
    }

    function fileUrl(path: string): string {
        if (!path)
            return "";
        const parts = String(path).split("/");
        for (let i = 0; i < parts.length; i++)
            parts[i] = encodeURIComponent(parts[i]);
        return "file://" + parts.join("/");
    }

    function isImagePath(path: string): bool {
        return /\.(png|jpe?g|webp|gif)$/i.test(path || "");
    }

    function addAttachment(raw: string): void {
        const p = normalizePath(raw);
        if (p.length === 0)
            return;
        for (let i = 0; i < root.attachments.length; i++) {
            if (root.attachments[i] === p)
                return;
        }
        root.attachments = root.attachments.concat([p]);
    }

    function removeAttachment(index: int): void {
        if (index < 0 || index >= root.attachments.length)
            return;
        const removed = root.attachments[index];
        const next = root.attachments.slice();
        next.splice(index, 1);
        root.attachments = next;
        if (root._clipFiles.indexOf(removed) !== -1) {
            root._cleanupClipFiles([removed]);
            root._clipFiles = root._clipFiles.filter(f => f !== removed);
        }
    }

    function clearAttachments(): void {
        root.attachments = [];
    }

    function _isPromptVisible(): bool {
        return ShellState.promptOpen && !ShellState.pickingFiles;
    }

    function _syncCompletionViewed(): void {
        if (root._isPromptVisible() && root.completionState.length > 0)
            root.completionState = "";
    }

    function clearCompletion(): void {
        root.completionState = "";
    }

    function _cleanupClipFiles(paths): void {
        if (!paths || paths.length === 0)
            return;
        clipCleanupProc.running = false;
        clipCleanupProc.command = ["rm", "-f"].concat(paths);
        clipCleanupProc.running = true;
    }

    function pasteClipboardImage(fallbackFn): void {
        if (clipPasteProc.running)
            return;
        root._clipFallback = fallbackFn;
        root._clipMatchedImage = false;
        clipTimeout.restart();
        clipPasteProc.running = true;
    }

    function _ensureAssistantIndex(): int {
        const count = messagesModel.count;
        if (count === 0 || messagesModel.get(count - 1).role !== "assistant") {
            messagesModel.append({
                role: "assistant",
                text: "",
                imagesJson: "[]",
                toolsJson: "[]"
            });
            return messagesModel.count - 1;
        }
        return count - 1;
    }

    function handleEvent(line: string): void {
        const trimmed = (line || "").trim();
        if (trimmed.length === 0)
            return;

        let ev = null;
        try {
            ev = JSON.parse(trimmed);
        } catch (e) {
            return;
        }
        if (!ev || !ev.type)
            return;

        switch (ev.type) {
        case "state": {
            const prevSession = root.sessionId;
            const nextSession = ev.sessionId || "";
            // Only clear history when switching between two live sessions while idle;
            // never wipe an in-flight local prompt, mid-session re-auth, or crashed output.
            if (!root._localPromptPending && !root.busy && !ev.busy && prevSession.length > 0 && nextSession.length > 0 && nextSession !== prevSession) {
                messagesModel.clear();
                root.completionState = "";
            }
            root.sessionId = nextSession;
            root.authenticating = Boolean(ev.authenticating);
            root.busy = Boolean(ev.busy);
            root.agentName = ev.agentName || "";
            root.agentVersion = ev.agentVersion || "";
            const hadPerm = root.pendingPermission !== null;
            root.pendingPermission = ev.pendingPermission || null;
            root.pendingAuth = ev.pendingAuth || null;
            if (root.pendingAuth !== null) {
                root.authMessage = "";
                root.statusText = "Sign-in required";
            } else if (root.authenticating) {
                root.authMessage = ev.authName
                    ? ("Sign in (" + ev.authName + ") in your browser…")
                    : "Sign in in your browser…";
                root.statusText = root.authMessage;
            } else {
                root.authMessage = "";
                if (!root.busy)
                    root.statusText = "";
                else if (root.statusText.length === 0 || (hadPerm && root.pendingPermission === null && root.statusText === "Approval needed"))
                    root.statusText = "Working…";
            }
            Theme.syncOverlayState(
                Boolean(ev.previewing),
                ev.activeSnapshot || "",
                ev.lastRecovery || ""
            );
            break;
        }

        case "history": {
            if (root._localPromptPending)
                break;
            if (ev.sessionId && root.sessionId && ev.sessionId !== root.sessionId)
                break;
            const list = Array.isArray(ev.messages) ? ev.messages : [];
            if (list.length === 0)
                break;
            messagesModel.clear();
            for (let i = 0; i < list.length; i++) {
                const m = list[i];
                if (!m || !m.role)
                    continue;
                messagesModel.append({
                    role: String(m.role),
                    text: String(m.text || ""),
                    imagesJson: JSON.stringify(Array.isArray(m.images) ? m.images : []),
                    toolsJson: JSON.stringify(Array.isArray(m.tools) ? m.tools : [])
                });
            }
            break;
        }

        case "prompt_started":
            root.completionState = "";
            root.busy = true;
            if (root._localPromptPending) {
                root._localPromptPending = false;
                root.attachments = [];
            } else {
                messagesModel.append({
                    role: "user",
                    text: ev.promptText || "(external prompt)",
                    imagesJson: "[]",
                    toolsJson: "[]"
                });
                messagesModel.append({
                    role: "assistant",
                    text: "",
                    imagesJson: "[]",
                    toolsJson: "[]"
                });
                root.statusText = "Thinking…";
            }
            break;

        case "update": {
            const u = ev.update;
            if (!u)
                break;
            if (u.kind === "agent_message_chunk") {
                const chunk = u.content && u.content.text ? u.content.text : "";
                if (chunk.length > 0) {
                    const idx = _ensureAssistantIndex();
                    const cur = messagesModel.get(idx).text || "";
                    messagesModel.setProperty(idx, "text", cur + chunk);
                }
                root.statusText = "Responding…";
            } else if (u.kind === "agent_thought_chunk") {
                root.statusText = "Thinking…";
            } else if (u.kind === "tool_call" || u.kind === "tool_call_update") {
                const idx = _ensureAssistantIndex();
                let tools = [];
                try {
                    tools = JSON.parse(messagesModel.get(idx).toolsJson || "[]");
                } catch (e) {
                    tools = [];
                }
                const id = u.toolCallId || ("tool-" + tools.length);
                let found = false;
                for (let i = 0; i < tools.length; i++) {
                    if (tools[i].id === id) {
                        tools[i] = {
                            id: id,
                            title: u.title || tools[i].title,
                            status: u.status || tools[i].status
                        };
                        found = true;
                        break;
                    }
                }
                if (!found) {
                    tools.push({
                        id: id,
                        title: u.title || u.toolKind || "Tool call",
                        status: u.status || "in_progress"
                    });
                }
                messagesModel.setProperty(idx, "toolsJson", JSON.stringify(tools));
                root.statusText = u.title || "Working…";
            }
            break;
        }

        case "permission_request":
            root.pendingPermission = {
                requestId: ev.requestId || "",
                sessionId: ev.sessionId || "",
                toolCall: ev.toolCall || { title: "Tool call" },
                options: ev.options || []
            };
            root.statusText = "Approval needed";
            break;

        case "auth_request":
            root.pendingAuth = {
                requestId: ev.requestId || "",
                agentName: ev.agentName || "",
                methods: ev.authMethods || []
            };
            root.statusText = "Sign-in required";
            break;

        case "auth_status":
            root.pendingAuth = null;
            if (ev.kind === "authenticating") {
                root._authFailed = false;
                root.authenticating = true;
                root.authMessage = ev.authName
                    ? ("Sign in (" + ev.authName + ") in your browser…")
                    : "Sign in in your browser…";
                root.statusText = root.authMessage;
                root.authStarted();
            } else if (ev.kind === "done") {
                root._authFailed = false;
                root.authenticating = false;
                root.authMessage = "";
                root.statusText = "Signed in · continuing…";
                root.authFinished(true);
            } else if (ev.kind === "failed") {
                root._authFailed = true;
                root.authenticating = false;
                root.authMessage = "";
                root.lastError = "Sign-in did not finish (" + (ev.error || "cancelled") + "). Try again or sign in with your configured ACP agent.";
                root.authFinished(false);
            }
            break;

        case "prompt_done": {
            const hasError = Boolean((ev.error && ev.error.length > 0) || root._authFailed);
            const wasCancelled = ev.stopReason === "cancelled";
            root.authenticating = false;
            root.busy = false;
            root.authMessage = "";
            root.statusText = "";
            root.pendingPermission = null;
            root.pendingAuth = null;
            root._localPromptPending = false;
            if (ev.error && ev.error.length > 0 && !root._authFailed)
                root.lastError = ev.error;
            root._authFailed = false;
            if (!root._isPromptVisible()) {
                if (hasError)
                    root.completionState = "error";
                else if (!wasCancelled)
                    root.completionState = "done";
                else
                    root.completionState = "";
            } else {
                root.completionState = "";
            }
            break;
        }

        case "watchdog": {
            let notice = "";
            if (ev.kind === "recovered")
                notice = "Shell recovered (" + (ev.recovery || "reverted") + "). Your draft was preserved for inspection.";
            else if (ev.kind === "recovery_error")
                notice = "Shell crash recovery failed: " + (ev.recovery || "unknown error");
            else
                break;
            messagesModel.append({
                role: "system",
                text: notice,
                imagesJson: "[]",
                toolsJson: "[]"
            });
            break;
        }

        case "error":
            root.lastError = ev.error || "Unknown error";
            root.authenticating = false;
            root.authMessage = "";
            root.pendingAuth = null;
            if (root._localPromptPending) {
                root._localPromptPending = false;
                root.busy = false;
                root.statusText = "";
                if (!root._isPromptVisible())
                    root.completionState = "error";
                if (messagesModel.count >= 2 &&
                    messagesModel.get(messagesModel.count - 1).role === "assistant" &&
                    messagesModel.get(messagesModel.count - 2).role === "user") {
                    messagesModel.remove(messagesModel.count - 2, 2);
                }
            }
            root.sendCommand({ type: "status" });
            break;
        }
    }
}
