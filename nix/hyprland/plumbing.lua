-- knit Core Quickshell plumbing for Hyprland (loaded before host and user Lua).

local promptBind = _G.knit_prompt_bind
if promptBind == nil then
	promptBind = "SUPER + SHIFT + SPACE"
end
if promptBind ~= "" then
	hl.bind(promptBind, hl.dsp.exec_cmd("knit inspect ipc togglePrompt"))
end

hl.layer_rule({
	name = "quickshell-bar-blur",
	match = { namespace = "^shell-bar$" },
	blur = true,
	ignore_alpha = 0.1,
	xray = true,
})

hl.layer_rule({
	name = "quickshell-drawer-blur",
	match = { namespace = "^shell-drawer$" },
	blur = true,
	ignore_alpha = 0.1,
})

hl.layer_rule({
	name = "quickshell-prompt-blur",
	match = { namespace = "^shell-prompt$" },
	blur = true,
	ignore_alpha = 0.1,
})
