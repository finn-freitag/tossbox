{
  description = "TossBox: throwaway devices on your own hardware (tb command-line client)";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      # Version reported by `tb version` (the commit the flake was built from).
      version = "git-${self.shortRev or self.dirtyShortRev or "dirty"}";

      mkTb = pkgs: pkgs.buildGoModule {
        pname = "tb";
        inherit version;
        src = self;

        # Must be updated whenever the Go dependencies (go.mod/go.sum) change,
        # see docs/CLI.md ("Updating the Nix package").
        vendorHash = "sha256-IpW1+OhZdp1tK4s94iH0jKaop06b1iGT3XD1Ky7YWDA=";

        subPackages = [ "cmd/tb" ];
        env.CGO_ENABLED = "0";
        ldflags = [
          "-s"
          "-w"
          "-X github.com/finn-freitag/tossbox/internal/version.Version=${version}"
        ];

        meta = {
          description = "Command-line client for TossBox, self-hosted throwaway devices";
          homepage = "https://github.com/finn-freitag/tossbox";
          license = pkgs.lib.licenses.mit;
          mainProgram = "tb";
        };
      };
    in
    {
      packages = forAllSystems (pkgs: rec {
        tb = mkTb pkgs;
        default = tb;
      });

      apps = forAllSystems (pkgs: rec {
        tb = { type = "app"; program = "${mkTb pkgs}/bin/tb"; meta = (mkTb pkgs).meta; };
        default = tb;
      });

      overlays.default = final: _prev: {
        tossbox-cli = mkTb final;
        tb = mkTb final;
      };

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [ go nodejs_24 postgresql ];
        };
      });
    };
}
