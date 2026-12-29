{
  description = "Wrapper API for web AI chats (Google AI Mode, ChatGPT, Brave, Lumo, Mercury, Ecosia and more; Meta AI on WhatsApp Web): OpenAI-compatible localhost daemon with a sandboxed agent harness, operation chains, an MCP server, a free-cloud catalog and account-free tunnels";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };
        wrapi = pkgs.buildGoModule {
          pname = "wrapi";
          version = "0.23.1";
          src = self;
          # Dependencies are vendored in-repo (go mod vendor), so no
          # separate vendor hash is needed.
          vendorHash = null;
          subPackages = [ "cmd/wrapi" ];
          CGO_ENABLED = 0;
          ldflags = [ "-s" "-w" "-X main.version=0.23.1" ];
          nativeBuildInputs = [ pkgs.installShellFiles pkgs.makeWrapper ];
          postInstall = ''
            install -Dm644 -t $out/share/wrapi/drivers ${self}/drivers/*.json
            cp -r ${self}/plugin $out/share/wrapi/plugin
            chmod -R u+w $out/share/wrapi/plugin
            rm $out/share/wrapi/plugin/embed.go
            install -Dm644 ${self}/LICENSE $out/share/licenses/wrapi/LICENSE
            install -d $out/lib/systemd/user
            substitute ${./packaging/wrapi.service} $out/lib/systemd/user/wrapi.service \
              --replace-fail /usr/bin/wrapi $out/bin/wrapi
            install -Dm644 -t $out/share/applications ${self}/packaging/desktop/szmelc-wrapi.desktop
            install -Dm644 -t $out/share/icons/hicolor/scalable/apps ${self}/packaging/desktop/wrapi.svg
            for s in 256 128 64 32; do
              install -Dm644 ${self}/packaging/desktop/wrapi-$s.png $out/share/icons/hicolor/''${s}x$s/apps/wrapi.png
            done
            # Xvfb for the virtual mode, bubblewrap for `wrapi agent`, ssh for `wrapi cloud tunnel`.
            wrapProgram $out/bin/wrapi --suffix PATH : ${pkgs.lib.makeBinPath [ pkgs.xorg.xorgserver pkgs.bubblewrap pkgs.openssh pkgs.sqlite pkgs.libsecret ]}
            installShellCompletion --cmd wrapi \
              --bash <($out/bin/wrapi completion bash) \
              --zsh <($out/bin/wrapi completion zsh) \
              --fish <($out/bin/wrapi completion fish)
          '';
          # One smoke check that the binary runs.
          doCheck = false;
          meta = with pkgs.lib; {
            description = "Wrapper API for web AI chats: OpenAI-compatible localhost daemon with a sandboxed agent harness, operation chains, an MCP server, a free-cloud catalog and account-free tunnels";
            homepage = "https://github.com/Szmelc-INC/WrAPI";
            license = licenses.mit;
            mainProgram = "wrapi";
            platforms = platforms.linux;
          };
        };
      in {
        packages.default = wrapi;
        packages.wrapi = wrapi;

        apps.default = {
          type = "app";
          program = "${wrapi}/bin/wrapi";
        };

        devShells.default = pkgs.mkShell {
          packages = with pkgs; [ go gopls ];
        };
      });
}
