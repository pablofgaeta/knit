pragma Singleton

import Quickshell
import Quickshell.Services.Pipewire

Singleton {
    id: root

    readonly property PwNode sink: Pipewire.defaultAudioSink
    readonly property PwNode source: Pipewire.defaultAudioSource

    // Binding default nodes via PwObjectTracker is required to read/write .audio properties.
    PwObjectTracker {
        objects: [root.sink, root.source]
    }

    readonly property bool hasAudio: sink !== null && sink !== undefined && sink.ready
    readonly property bool muted: sink?.audio?.muted ?? false
    readonly property real volume: sink?.audio?.volume ?? 0.0
    readonly property int volumePercent: Math.round(volume * 100)
    readonly property string sinkLabel: {
        if (!sink)
            return "No output";
        return sink.description || sink.nickname || sink.name || "Audio output";
    }

    readonly property bool hasMic: source !== null && source !== undefined && source.ready
    readonly property bool micMuted: source?.audio?.muted ?? false
    readonly property string micLabel: source?.description || source?.nickname || "Microphone"

    function setVolume(value: real): void {
        if (!sink?.ready || !sink?.audio)
            return;
        sink.audio.volume = Math.max(0.0, Math.min(1.0, value));
    }

    function stepVolume(delta: real): void {
        setVolume(volume + delta);
    }

    function toggleMute(): void {
        if (!sink?.ready || !sink?.audio)
            return;
        sink.audio.muted = !sink.audio.muted;
    }

    function toggleMicMute(): void {
        if (!source?.ready || !source?.audio)
            return;
        source.audio.muted = !source.audio.muted;
    }
}
