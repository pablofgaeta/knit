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
  };

  config = lib.mkIf cfg.enable {
    programs.dconf.enable = true;

    programs.hyprland = {
      enable = true;
      withUWSM = true;
    };

    xdg.portal = {
      enable = true;
      extraPortals = [pkgs.xdg-desktop-portal-gtk];
    };

    security.rtkit.enable = true;
    services.pipewire = {
      enable = true;
      alsa = {
        enable = true;
        support32Bit = true;
      };
      pulse.enable = true;
    };

    services.flatpak.enable = true;
  };
}
