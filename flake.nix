{
  description = "knit — a NixOS desktop that's easy to customize without being easy to break";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs = {
    self,
    nixpkgs,
    treefmt-nix,
  }: let
    systems = ["x86_64-linux" "aarch64-linux"];
    forEachSystem = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    treefmt = forEachSystem (pkgs: treefmt-nix.lib.evalModule pkgs ./treefmt.nix);
  in {
    packages = forEachSystem (pkgs: let
      knit = pkgs.callPackage ./nix/packages/knit.nix {};
    in {
      inherit knit;
      shell = pkgs.runCommand "knit-shell" {} ''
        cp -r ${./shell} "$out"
      '';
      default = knit;
    });

    homeManagerModules = {
      knit = import ./nix/modules/home.nix self;
      default = self.homeManagerModules.knit;
    };

    nixosModules = {
      knit = import ./nix/modules/nixos.nix;
      default = self.nixosModules.knit;
    };

    checks = forEachSystem (pkgs: {
      knit = self.packages.${pkgs.stdenv.hostPlatform.system}.knit;
      formatting = treefmt.${pkgs.stdenv.hostPlatform.system}.config.build.check self;
    });

    devShells = forEachSystem (pkgs: {
      default = pkgs.mkShell {
        packages = [
          pkgs.go
          pkgs.gopls
          pkgs.gitleaks
          pkgs.jujutsu
          treefmt.${pkgs.stdenv.hostPlatform.system}.config.build.wrapper
        ];
      };
    });

    formatter = forEachSystem (pkgs: treefmt.${pkgs.stdenv.hostPlatform.system}.config.build.wrapper);
  };
}
