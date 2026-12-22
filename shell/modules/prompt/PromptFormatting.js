.pragma library

function escapeHtml(s) {
    return String(s)
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;");
}

function styledAnchor(url, innerHtml, hex) {
    return '<a href="' + escapeHtml(url) + '" style="color:' + hex + ';text-decoration:underline;">' + innerHtml + '</a>';
}

function trimBareUrl(rawUrl) {
    var url = rawUrl;
    var suffix = "";
    while (url.length > 0) {
        var last = url[url.length - 1];
        if (last === "." || last === "," || last === ";" || last === ":" || last === "!" || last === "?") {
            suffix = last + suffix;
            url = url.slice(0, -1);
            continue;
        }
        if (last === ")") {
            var opens = (url.match(/\(/g) || []).length;
            var closes = (url.match(/\)/g) || []).length;
            if (closes > opens) {
                suffix = last + suffix;
                url = url.slice(0, -1);
                continue;
            }
        }
        break;
    }
    return { url: url, suffix: suffix };
}

function formatAssistantText(raw, accentColor) {
    if (!raw)
        return "";
    var hex = String(accentColor);
    return String(raw).replace(
        /(```[\s\S]*?(?:```|$))|\[([^\]]+)\]\(((?:[^()\s]|\([^()\s]*\))+)\)|(`[^`\n]+`)|<((?:https?|file):\/\/[^>\s]+)>|\b(https?:\/\/[^\s<>"']+)/g,
        function (match, fenced, label, mdUrl, inlineCode, angleUrl, bareUrl, offset, full) {
            if (fenced || inlineCode)
                return match;
            if (label !== undefined && mdUrl !== undefined) {
                if (offset > 0 && full[offset - 1] === "!")
                    return match;
                var inner = escapeHtml(label);
                if (label.length >= 2 && label[0] === "`" && label[label.length - 1] === "`") {
                    inner = "<code>" + escapeHtml(label.slice(1, -1)) + "</code>";
                }
                return styledAnchor(mdUrl, inner, hex);
            }
            if (angleUrl !== undefined) {
                return styledAnchor(angleUrl, escapeHtml(angleUrl), hex);
            }
            if (bareUrl !== undefined) {
                var trimmed = trimBareUrl(bareUrl);
                if (!trimmed.url)
                    return match;
                return styledAnchor(trimmed.url, escapeHtml(trimmed.url), hex) + trimmed.suffix;
            }
            return match;
        }
    );
}
