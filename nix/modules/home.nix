self: {
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.programs.knit;
  defaultPackage = self.packages.${pkgs.stdenv.hostPlatform.system}.knit;
  shellSource = ../../shell;
  escapeSystemdEnv = s: builtins.replaceStrings ["\\" "\"" "%"] ["\\\\" "\\\"" "%%"] s;

  defaultsFile = pkgs.writeText "knit-defaults.json" (builtins.toJSON {
    compositor = cfg.compositor.backend;
    shell = cfg.shell.backend;
    flakePath = cfg.flakePath;
    lightWallpaper = cfg.lightWallpaper;
    darkWallpaper = cfg.darkWallpaper;
    agent = {
      command = cfg.agent.command;
      approvalPolicy = cfg.agent.approvalPolicy;
      sessionMode = cfg.agent.sessionMode;
      model = cfg.agent.model;
      autoPreview = cfg.agent.autoPreview;
    };
  });

  hyprVarsFile = pkgs.writeText "knit-hypr-vars.lua" ''
    knit_terminal = ${lib.generators.toLua {} cfg.compositor.terminal}
    knit_prompt_bind = ${lib.generators.toLua {} cfg.compositor.promptBind}
  '';
in {
  options.programs.knit = {
    enable = lib.mkEnableOption "knit desktop shell and agent runtime";

    package = lib.mkOption {
      type = lib.types.package;
      default = defaultPackage;
      description = "The knit CLI package to install.";
    };

    lightWallpaper = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Default wallpaper path applied in light mode.";
    };

    darkWallpaper = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Default wallpaper path applied in dark mode.";
    };

    flakePath = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Writable path to the host Nix flake for System Nix lane workflows.";
    };

    compositor = {
      backend = lib.mkOption {
        type = lib.types.enum ["hyprland" "none"];
        default = "hyprland";
        description = "Compositor backend integrated by knit.";
      };

      preset = lib.mkOption {
        type = lib.types.enum ["default" "minimal"];
        default = "default";
        description = "Amount of Core compositor configuration loaded before host and user overrides.";
      };

      terminal = lib.mkOption {
        type = lib.types.str;
        default = "ghostty";
        description = "Default terminal command used by the default compositor preset.";
      };

      promptBind = lib.mkOption {
        type = lib.types.str;
        default = "SUPER + SHIFT + SPACE";
        description = "Hyprland keybinding to toggle the knit prompt bar (empty disables the default binding).";
      };
    };

    shell = {
      backend = lib.mkOption {
        type = lib.types.enum ["quickshell" "none"];
        default = "quickshell";
        description = "Desktop shell backend supervised by knit.";
      };
    };

    agent = {
      command = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [];
        description = "ACP agent command argv; empty falls back to KNIT_AGENT_CMD or [\"agy\" \"acp\"].";
      };

      approvalPolicy = lib.mkOption {
        type = lib.types.enum ["draft" "ask"];
        default = "draft";
        description = "Permission approval policy for ACP tool calls.";
      };

      sessionMode = lib.mkOption {
        type = lib.types.str;
        default = "auto";
        description = "Preferred ACP session mode requested via session/set_mode when advertised by the agent (e.g. \"auto\", \"default\", \"accept-edits\", or \"\" to keep the server default).";
      };

      model = lib.mkOption {
        type = lib.types.str;
        default = "gemini-helium-medium";
        description = "Preferred ACP model ID requested via session/set_model when advertised by the agent; empty keeps the server default and unadvertised IDs are ignored.";
      };

      autoPreview = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = "Automatically preview and reload desktop changes after an agent turn modifies draft/.";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    fonts.fontconfig.enable = lib.mkDefault true;

    home.sessionVariables =
      lib.optionalAttrs (cfg.lightWallpaper != "") {
        KNIT_LIGHT_WALLPAPER = cfg.lightWallpaper;
      }
      // lib.optionalAttrs (cfg.darkWallpaper != "") {
        KNIT_DARK_WALLPAPER = cfg.darkWallpaper;
      };

    home.packages = with pkgs;
      [
        cfg.package
        grim
        wl-clipboard
        inter
        ibm-plex
      ]
      ++ lib.optionals (cfg.shell.backend == "quickshell") [
        quickshell
        qt6.qtwayland
        qt6.qtsvg
        qt6.qtdeclarative
      ]
      ++ lib.optionals (cfg.compositor.backend == "hyprland" && cfg.compositor.preset == "default") [
        brightnessctl
        playerctl
      ]
      ++ lib.optional (
        cfg.compositor.backend
        == "hyprland"
        && cfg.compositor.preset == "default"
        && cfg.compositor.terminal == "ghostty"
      )
      ghostty;

    xdg.configFile =
      {
        "knit/defaults.json".source = defaultsFile;
      }
      // lib.optionalAttrs (cfg.shell.backend == "quickshell") {
        "quickshell".source = shellSource;
      };

    wayland.windowManager.hyprland = lib.mkIf (cfg.compositor.backend == "hyprland") {
      enable = lib.mkDefault true;
      configType = lib.mkDefault "lua";
      systemd.enable = lib.mkDefault false;

      extraLuaFiles =
        lib.optionalAttrs (cfg.shell.backend == "quickshell" || cfg.compositor.preset == "default") {
          "00-knit-00-vars" = {
            content = hyprVarsFile;
            autoLoad = true;
          };
        }
        // lib.optionalAttrs (cfg.shell.backend == "quickshell") {
          "00-knit-01-plumbing" = {
            content = ../hyprland/plumbing.lua;
            autoLoad = true;
          };
        }
        // lib.optionalAttrs (cfg.compositor.preset == "default") {
          "00-knit-02-defaults" = {
            content = ../hyprland/defaults.lua;
            autoLoad = true;
          };
        };

      extraConfig = lib.mkIf (config.wayland.windowManager.hyprland.configType == "lua") (lib.mkAfter ''
        local _knit_xdg = os.getenv("XDG_DATA_HOME")
        local _knit_home = os.getenv("HOME")
        local _knit_data_home = (_knit_xdg and _knit_xdg ~= "") and _knit_xdg or (_knit_home and (_knit_home .. "/.local/share"))
        if _knit_data_home then
          local _knit_path = _knit_data_home .. "/knit/active/compositor/hypr.lua"
          local _f = io.open(_knit_path, "r")
          if _f then
            _f:close()
          else
            _knit_path = _knit_data_home .. "/knit/active/hypr.lua"
            _f = io.open(_knit_path, "r")
            if _f then
              _f:close()
            else
              _knit_path = nil
            end
          end
          if _knit_path then
            local _chunk, _lerr = loadfile(_knit_path)
            if not _chunk then
              print("knit: failed to parse " .. _knit_path .. ": " .. tostring(_lerr))
            else
              local _ok, _rerr = pcall(_chunk)
              if not _ok then
                print("knit: error running " .. _knit_path .. ": " .. tostring(_rerr))
              end
            end
          end
        end
      '');
    };

    systemd.user.services.knit = {
      Unit = {
        Description = "knit desktop supervisor and agent daemon";
        After = ["graphical-session.target"];
        PartOf = ["graphical-session.target"];
        StartLimitIntervalSec = 60;
        StartLimitBurst = 3;
        X-Restart-Triggers =
          ["${defaultsFile}"]
          ++ lib.optional (cfg.shell.backend == "quickshell") "${shellSource}";
      };
      Service = {
        ExecStart = "${cfg.package}/bin/knit run";
        Environment =
          lib.optional (cfg.lightWallpaper != "") "\"KNIT_LIGHT_WALLPAPER=${escapeSystemdEnv cfg.lightWallpaper}\""
          ++ lib.optional (cfg.darkWallpaper != "") "\"KNIT_DARK_WALLPAPER=${escapeSystemdEnv cfg.darkWallpaper}\"";
        Restart = "on-failure";
        RestartSec = 1;
        RestartPreventExitStatus = 2;
      };
      Install.WantedBy = ["graphical-session.target"];
    };
  };
}
