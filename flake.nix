{
  description = "porthole-tv: bare-bones Go + mpv Live TV & Jellyfin client for Pi 4";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in {
      packages = forAllSystems (pkgs: {
        default = pkgs.buildGoModule {
          pname = "porthole-tv";
          version = "0.1.0";
          src = ./.;
          vendorHash = null;
          nativeBuildInputs = [ pkgs.makeWrapper ];
          postInstall = ''
            wrapProgram $out/bin/porthole-tv \
              --prefix PATH : ${pkgs.lib.makeBinPath [ pkgs.mpv ]}
          '';
        };
      });
    };
}
