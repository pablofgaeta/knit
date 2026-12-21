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
in {
  options.programs.knit = {
    enable = lib.mkEnableOption "knit desktop shell";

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
  };

  config = lib.mkIf cfg.enable {
    fonts.fontconfig.enable = true;

    home.sessionVariables =
      lib.optionalAttrs (cfg.lightWallpaper != "") {
        KNIT_LIGHT_WALLPAPER = cfg.lightWallpaper;
      }
      // lib.optionalAttrs (cfg.darkWallpaper != "") {
        KNIT_DARK_WALLPAPER = cfg.darkWallpaper;
      };

    home.packages = with pkgs; [
      cfg.package
      quickshell
      qt6.qtwayland
      qt6.qtsvg
      qt6.qtdeclarative
      grim
      wl-clipboard
      inter
      ibm-plex
    ];

    xdg.configFile."quickshell".source = shellSource;
    xdg.configFile."knit/defaults.json".text = builtins.toJSON {
      lightWallpaper = cfg.lightWallpaper;
      darkWallpaper = cfg.darkWallpaper;
    };

    systemd.user.services.quickshell = {
      Unit = {
        Description = "knit Quickshell desktop environment";
        After = ["graphical-session.target"];
        PartOf = ["graphical-session.target"];
        StartLimitIntervalSec = 60;
        StartLimitBurst = 3;
        X-Restart-Triggers = ["${shellSource}"];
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
