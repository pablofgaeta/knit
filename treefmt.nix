{...}: {
  projectRootFile = "flake.nix";

  programs = {
    alejandra.enable = true;
    gofmt.enable = true;

    prettier = {
      enable = true;
      includes = [
        "*.json"
        "*.md"
        "*.yaml"
        "*.yml"
      ];
    };
  };
}
