{
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.services.knit;
in {
  options.services.knit = {
    enable = lib.mkEnableOption "knit core Wayland desktop OS layer";

    compositor = lib.mkOption {
      type = lib.types.enum ["hyprland" "none"];
      default = "hyprland";
      description = "Compositor backend configured by knit at the NixOS level.";
    };
  };

  config = lib.mkIf cfg.enable {
    programs.dconf.enable = lib.mkDefault true;

    programs.hyprland = lib.mkIf (cfg.compositor == "hyprland") {
      enable = lib.mkDefault true;
      withUWSM = lib.mkDefault true;
    };

    xdg.portal = {
      enable = lib.mkDefault true;
      extraPortals = [pkgs.xdg-desktop-portal-gtk];
    };

    security.rtkit.enable = lib.mkDefault true;
    services.pipewire = {
      enable = lib.mkDefault true;
      alsa = {
        enable = lib.mkDefault true;
        support32Bit = lib.mkDefault true;
      };
      pulse.enable = lib.mkDefault true;
    };

    services.flatpak.enable = lib.mkDefault true;
  };
}
