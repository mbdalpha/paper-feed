{
  description = "Paper Feed: a paper catalog server, its NixOS module, and the Android reader";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: {
        paperfeed = pkgs.callPackage ./nix/package.nix { };
        default = self.packages.${pkgs.stdenv.hostPlatform.system}.paperfeed;
      });

      nixosModules.default = ./nix/module.nix;

      checks = forAllSystems (
        pkgs:
        {
          # Building the package runs go vet and the Go tests.
          paperfeed = self.packages.${pkgs.stdenv.hostPlatform.system}.paperfeed;
        }
        // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          vm = pkgs.testers.runNixOSTest ./nix/vm-test.nix;
          vm-tailcat = pkgs.testers.runNixOSTest ./nix/vm-tailcat.nix;
        }
      );

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.gopls
          ];
        };
      });
    };
}
