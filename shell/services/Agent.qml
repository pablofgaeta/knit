pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Io

// Persistent local Unix-socket client for knit's ACP daemon (`$XDG_RUNTIME_DIR/knit.sock`).
Singleton {
    id: root

    readonly property string runtimeDir: Quickshell.env("XDG_RUNTIME_DIR") || "/tmp"
    readonly property string socketPath: runtimeDir + "/knit.sock"
    readonly property bool connected: daemonSocket.connected

    property bool busy: false
    property string sessionId: ""
    property string agentName: ""
    property string agentVersion: ""
    property string statusText: ""
    property string lastError: ""
    property var messages: []
    property var pendingPermission: null
    property var attachments: []

    property var _clipFallback: null
    property bool _clipMatchedImage: false

    Socket {
        id: daemonSocket
        path: root.socketPath
        connected: true

        onConnectedChanged: {
            if (connected) {
                root.lastError = "";
                root.sendCommand({ type: "status" });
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
        onTriggered: daemonSocket.connected = true
    }

    Process {
        id: overlayProc
    }

    Process {
        id: clipPasteProc
        command: [
            "sh",
            "-c",
            "if wl-paste --list-types 2>/dev/null | grep -q '^image/png'; then f=\"${XDG_RUNTIME_DIR:-/tmp}/knit-clip-$(date +%s%N).png\" && wl-paste --type image/png > \"$f\" && printf '%s\\n' \"$f\"; fi"
        ]

        stdout: SplitParser {
            onRead: line => {
                const path = line.trim();
                if (path.length > 0) {
                    root._clipMatchedImage = true;
                    root.addAttachment(path);
                }
            }
        }

        onExited: {
            if (!root._clipMatchedImage && typeof root._clipFallback === "function") {
                const fn = root._clipFallback;
                root._clipFallback = null;
                fn();
                return;
            }
            root._clipFallback = null;
        }
    }

    function sendCommand(obj): bool {
        if (!daemonSocket.connected)
            return false;
        daemonSocket.write(JSON.stringify(obj) + "\n");
        daemonSocket.flush();
        return true;
    }

    function sendPrompt(text: string): void {
        const trimmed = (text || "").trim();
        const imgs = root.attachments.slice();
        if (trimmed.length === 0 && imgs.length === 0)
            return;

        if (!daemonSocket.connected) {
            root.lastError = "Daemon offline — start knit with 'knit run'";
            return;
        }

        root.lastError = "";
        root.busy = true;
        root.statusText = "Thinking…";
        root.messages = root.messages.concat([
            {
                role: "user",
                text: trimmed,
                images: imgs,
                tools: []
            },
            {
                role: "assistant",
                text: "",
                images: [],
                tools: []
            }
        ]);
        root.attachments = [];

        root.sendCommand({
            type: "prompt",
            text: trimmed,
            images: imgs
        });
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

    function resetSession(): void {
        if (daemonSocket.connected)
            root.sendCommand({ type: "reset" });
        root.messages = [];
        root.lastError = "";
        root.statusText = "";
        root.pendingPermission = null;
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
        const next = root.attachments.slice();
        next.splice(index, 1);
        root.attachments = next;
    }

    function clearAttachments(): void {
        root.attachments = [];
    }

    function pasteClipboardImage(fallbackFn): void {
        root._clipFallback = fallbackFn;
        root._clipMatchedImage = false;
        clipPasteProc.running = false;
        clipPasteProc.running = true;
    }

    function _ensureAssistantMessage(): var {
        const next = root.messages.slice();
        if (next.length === 0 || next[next.length - 1].role !== "assistant") {
            next.push({
                role: "assistant",
                text: "",
                images: [],
                tools: []
            });
        }
        return next;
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
        case "state":
            root.sessionId = ev.sessionId || "";
            root.busy = Boolean(ev.busy);
            root.agentName = ev.agentName || "";
            root.agentVersion = ev.agentVersion || "";
            root.pendingPermission = ev.pendingPermission || null;
            if (!root.busy)
                root.statusText = "";
            break;

        case "update": {
            const u = ev.update;
            if (!u)
                break;
            if (u.kind === "agent_message_chunk") {
                const chunk = u.content && u.content.text ? u.content.text : "";
                if (chunk.length > 0) {
                    const next = _ensureAssistantMessage();
                    const last = Object.assign({}, next[next.length - 1]);
                    last.text = (last.text || "") + chunk;
                    next[next.length - 1] = last;
                    root.messages = next;
                }
                root.statusText = "Responding…";
            } else if (u.kind === "agent_thought_chunk") {
                root.statusText = "Thinking…";
            } else if (u.kind === "tool_call" || u.kind === "tool_call_update") {
                const next = _ensureAssistantMessage();
                const last = Object.assign({}, next[next.length - 1]);
                const tools = (last.tools || []).slice();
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
                last.tools = tools;
                next[next.length - 1] = last;
                root.messages = next;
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

        case "prompt_done":
            root.busy = false;
            root.statusText = "";
            root.pendingPermission = null;
            if (ev.error && ev.error.length > 0)
                root.lastError = ev.error;
            break;

        case "watchdog":
            root.messages = root.messages.concat([
                {
                    role: "system",
                    text: "Shell recovered (" + (ev.recovery || ev.kind || "crash loop") + "). Your draft was preserved for inspection.",
                    images: [],
                    tools: []
                }
            ]);
            break;

        case "error":
            root.lastError = ev.error || "Unknown error";
            break;
        }
    }
}
