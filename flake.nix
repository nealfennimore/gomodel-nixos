{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs =
    {
      self,
      nixpkgs,
      flake-utils,
    }:
    let
      goOverlay = import ./overlays/go/overlay.nix;
      gomodelOverlay = final: prev: {
        # The Go pin applies to gomodel only. Other Go packages keep the
        # nixpkgs Go.
        gomodel = final.callPackage ./pkgs/gomodel/package.nix {
          inherit (final.appendOverlays [ goOverlay ]) buildGo127Module go_1_27;
        };
        gomodel-plugins = final.gomodel.override { withPlugins = true; };
        # The gateway with intelligent routing (smart tiers and adaptive
        # selection). See pkgs/gomodel/routing.
        gomodel-routing = final.gomodel.override { withRouting = true; };
      };
    in
    {
      overlays.default = gomodelOverlay;

      # services.gomodel. The package defaults to this flake's build, so the
      # module works without the overlay.
      nixosModules.default = self.nixosModules.gomodel;
      nixosModules.gomodel =
        { lib, pkgs, ... }:
        {
          imports = [ ./nixos/module.nix ];
          services.gomodel.package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.gomodel;
        };
    }
    //
      flake-utils.lib.eachSystem
        [
          "x86_64-linux"
          "aarch64-linux"
          "aarch64-darwin"
        ]
        (
          system:
          let
            pkgs = import nixpkgs {
              inherit system;
              overlays = [ gomodelOverlay ];
            };
            packages = [
              pkgs.go
              pkgs.gnumake
              pkgs.gnutar
              pkgs.gzip
              pkgs.nodejs
              pkgs.prefetch-npm-deps
              pkgs.nix
              pkgs.nixfmt-rfc-style
              pkgs.python3
            ];
          in
          {
            packages = {
              default = pkgs.gomodel;
              inherit (pkgs) gomodel gomodel-plugins gomodel-routing;
              gomodel-swagger = pkgs.gomodel.override { withSwagger = true; };
              gomodel-dashboard = pkgs.gomodel.dashboard;
            };

            checks =
              let
                checks = {
                  inherit (pkgs) gomodel gomodel-routing;
                }
                // nixpkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
                  nixos-test = import ./nixos/tests/gomodel.nix {
                    inherit pkgs;
                    nixosModule = ./nixos/module.nix;
                  };
                };
              in
              checks
              // {
                # buzz-gate builds checks.<system>.default as its merge check.
                default = pkgs.linkFarm "gomodel-nixos-checks" checks;
              };

            formatter = pkgs.nixfmt-rfc-style;

            devShells.default = pkgs.mkShell {
              inherit packages;

              shellHook = "";
            };
          }
        );
}
