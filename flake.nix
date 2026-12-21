{
  description = "LOOM NixOS runtime profiles";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";
    # Yesterday's Node fixes have not reached the binary-cache channel yet.
    # Select only those packages, not an uncached desktop/OS dependency tree.
    nixpkgs-security.url = "github:NixOS/nixpkgs/ec33567eec32a0c1f6448ce858fc5a22193c8370";
    # Hermes v0.21.0 / v2026.8.31, peeled annotated tag. Keep its own
    # dependency lock: its Python/Node toolchain is independent of LOOM's.
    hermes-upstream.url = "github:NousResearch/hermes-agent/29112bef099274229cadff79cdff7bf7b99c4b77";
    # Native conversational runtime. Keep the legacy tool/recovery closure above
    # independent so a Hermes upgrade cannot replace working Codex Mac tools.
    hermes-runtime-upstream.url = "github:NousResearch/hermes-agent/d923a5eb487a17c0a68801bba9ef0f56c81040a8";
    # Basecamp v0.10.0; retain its separate Go 1.26 toolchain lock.
    basecamp-upstream.url = "github:basecamp/basecamp-cli/e4bfd014bf137771d454515b4f7314ce651ee096";
  };

  outputs =
    { self, nixpkgs, nixpkgs-security, hermes-upstream, hermes-runtime-upstream, basecamp-upstream }:
    let
      lib = nixpkgs.lib;
      securityOverlay = import ./nix/overlays/security-20261022.nix { inherit nixpkgs-security; };

      mkNixos =
        { system, modules }:
        lib.nixosSystem {
          inherit system;
          specialArgs = {
            inherit self;
          };
          modules = modules ++ [ { nixpkgs.overlays = [ securityOverlay ]; } ];
        };

      devShellSystems = [
        "aarch64-darwin"
        "x86_64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];

      forEachSystem =
        f:
        lib.genAttrs devShellSystems (
          system:
          f {
            inherit system;
            pkgs = import nixpkgs { inherit system; overlays = [ securityOverlay ]; };
          }
        );

      loomGoSource = import ./nix/lib/loom-go-source.nix { inherit lib; root = ./.; };
      loomMigrations = lib.fileset.toSource {
        root = ./migrations;
        fileset = lib.fileset.fileFilter (file: file.hasExt "sql") ./migrations;
      };
      loomDocs = lib.fileset.toSource { root = ./docs; fileset = ./docs; };
      loomAgentPack = lib.fileset.toSource { root = ./ai-loom-pack; fileset = ./ai-loom-pack; };

      mkGoPackage =
        {
          pkgs,
          name,
          subPackages,
          vendorHash ? "sha256-zu3h3s/JZ/xR+ummqnrjY/ivG6cru6+xVi4EQfA2lAc=",
          extraNoticeModules ? [ ],
        }:
        pkgs.buildGoModule {
          pname = name;
          version = "0.0.0-dev";
          src = loomGoSource;
          inherit subPackages;
          inherit vendorHash;

          ldflags = [
            "-s"
            "-w"
            "-X loom.local/loom/internal/version.Version=0.0.0-dev"
          ];

          postInstall = ''
            for module in \
              modernc.org/sqlite modernc.org/libc modernc.org/memory modernc.org/mathutil \
              github.com/dustin/go-humanize github.com/google/uuid github.com/ncruces/go-strftime \
              github.com/remyoudompheng/bigfft github.com/mattn/go-isatty golang.org/x/sync golang.org/x/sys \
              github.com/btcsuite/btcd/btcec/v2 github.com/btcsuite/btcd/chainhash/v2 \
              github.com/decred/dcrd/crypto/blake256 github.com/decred/dcrd/dcrec/secp256k1/v4 \
              ${lib.escapeShellArgs extraNoticeModules}
            do
              notices="$out/share/loom/licenses/$module"
              mkdir -p "$notices"
              find "vendor/$module" -maxdepth 1 -type f \
                \( -name 'LICENSE*' -o -name 'NOTICE*' -o -name 'COPYING*' -o -name 'PATENTS*' \) \
                -exec cp -t "$notices" {} +
            done
          '';
        };

      # Core staging compares the installed SQL in both packages. The CLI
      # resolves docs and the agent pack relative to its actual executable.
      withCoreMigrations = pkgs: goPackage: installAssets:
        pkgs.runCommand goPackage.name {
          inherit (goPackage) pname version meta;
          passthru = {
            inherit goPackage;
            inherit (goPackage) src subPackages;
          };
        } ''
          mkdir -p "$out/share/loom/migrations"
          cp -r ${goPackage}/bin "$out/"
          cp -r ${goPackage}/share/loom/licenses "$out/share/loom/"
          cp ${loomMigrations}/*.sql "$out/share/loom/migrations/"
          ${installAssets}
        '';
    in
    {
      packages = forEachSystem (
        { system, pkgs }:
        ({
          mina-matrix-teal = pkgs.writeText "mina-matrix-teal.yaml" (builtins.readFile ./nix/files/mina/skins/mina-matrix-teal.yaml);

          basecamp-cli = pkgs.callPackage ./nix/packages/basecamp-cli.nix {
            inherit basecamp-upstream system;
          };

          loomd = withCoreMigrations pkgs (mkGoPackage {
            inherit pkgs;
            name = "loomd";
            subPackages = [
              "cmd/loomd"
            ];
          }) "";

          loom-mcp = mkGoPackage {
            inherit pkgs;
            name = "loom-mcp";
            subPackages = [ "cmd/loom-mcp" ];
            extraNoticeModules = [
              "github.com/cespare/xxhash/v2"
              "github.com/go-logr/logr"
              "github.com/go-logr/stdr"
              "github.com/modelcontextprotocol/go-sdk"
              "github.com/google/jsonschema-go"
              "github.com/segmentio/asm"
              "github.com/segmentio/encoding"
              "github.com/yosida95/uritemplate/v3"
              "go.opentelemetry.io/auto/sdk"
              "go.opentelemetry.io/otel"
              "go.opentelemetry.io/otel/metric"
              "go.opentelemetry.io/otel/sdk"
              "go.opentelemetry.io/otel/sdk/metric"
              "go.opentelemetry.io/otel/trace"
              "golang.org/x/oauth2"
              "golang.org/x/time"
            ];
          };

          loom = withCoreMigrations pkgs (mkGoPackage {
            inherit pkgs;
            name = "loom";
            subPackages = [
              "cmd/loom"
              "cmd/loom-notes-dedup"
            ];
          }) ''
            cp -r ${loomDocs} "$out/share/loom/docs"
            cp -r ${loomAgentPack} "$out/share/loom/ai-loom-pack"
          '';

          loom-node-agent = mkGoPackage {
            inherit pkgs;
            name = "loom-node-agent";
            subPackages = [
              "cmd/loom-node-agent"
            ];
          };

          loom-mini-dashboard = mkGoPackage {
            inherit pkgs;
            name = "loom-mini-dashboard";
            subPackages = [
              "cmd/loom-mini-dashboard"
            ];
          };

          loom-application-launcher = mkGoPackage {
            inherit pkgs;
            name = "loom-application-launcher";
            subPackages = [ "cmd/loom-application-launcher" ];
          };
          loom-service-manager = mkGoPackage {
            inherit pkgs;
            name = "loom-service-manager";
            subPackages = [ "cmd/loom-service-manager" ];
            vendorHash = "sha256-zu3h3s/JZ/xR+ummqnrjY/ivG6cru6+xVi4EQfA2lAc=";
          };

          loom-project-preparation = mkGoPackage {
            inherit pkgs;
            name = "loom-project-preparation";
            subPackages = [ "cmd/loom-project-preparation" ];
          };

          loom-service-fixture = mkGoPackage {
            inherit pkgs;
            name = "loom-service-fixture";
            subPackages = [ "cmd/loom-service-fixture" ];
          };

          loom-restore-authority = mkGoPackage {
            inherit pkgs;
            name = "loom-restore-authority";
            subPackages = [ "cmd/loom-restore-authority" ];
          };

          default = self.packages.${system}.loomd;
        } // lib.optionalAttrs (lib.elem system [ "aarch64-darwin" "aarch64-linux" "x86_64-linux" ]) {
          hermes-agent = pkgs.callPackage ./nix/packages/hermes-agent.nix {
            inherit hermes-upstream system;
            inherit (self.packages.${system}) mac-computer-use-bridge;
          };
          hermes-native-agent = import ./nix/packages/hermes-native-agent.nix {
            inherit pkgs hermes-runtime-upstream system;
            chromium = if system == "x86_64-linux" then self.packages.${system}.agent-browser.chromium else null;
          };
          mac-computer-use-bridge = import ./nix/packages/mac-computer-use-bridge.nix {
            inherit hermes-upstream system;
          };
        } // lib.optionalAttrs (system == "x86_64-linux") {
          pg-search = pkgs.callPackage ./nix/packages/pg-search-bin.nix {
            postgresql = pkgs.postgresql_17;
          };
          notes-workspace-sync = pkgs.callPackage ./nix/packages/notes-workspace-sync.nix { };
          agent-browser = pkgs.callPackage ./nix/packages/agent-browser.nix {
            # Its build-only Node is not an exposed runtime. Retain the cached
            # upstream browser rather than rebuilding Chromium for a Node fix.
            chromium = nixpkgs.legacyPackages.${system}.chromium;
          };
          orca-headless = pkgs.callPackage ./nix/packages/orca-headless.nix { };
          proton-pass-cli = pkgs.callPackage ./nix/packages/proton-pass-cli.nix { };
        })
      );

      checks.x86_64-linux.orca-folder-bootstrap = import ./nix/checks/orca-folder-bootstrap.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        orca = self.packages.x86_64-linux.orca-headless;
      };

      nixosModules.loom-agents = import ./nix/modules/loom-agents.nix;
      nixosModules.loom-orca = import ./nix/modules/loom-orca.nix;

      nixosModules.loom-project-preparation = import ./nix/modules/loom-project-preparation.nix;
      checks.aarch64-linux.project-preparation-rendered = import ./nix/tests/project-preparation.nix {
        inherit lib self;
        pkgs = nixpkgs.legacyPackages.aarch64-linux;
      };
      checks.x86_64-linux.project-preparation-rendered = import ./nix/tests/project-preparation.nix {
        inherit lib self;
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };

      lib.projectApplicationArtifact = import ./nix/lib/project-application-artifact.nix { inherit lib; };
      # Private flakes supply their own host modules using these same pinned NixOS inputs.
      lib.mkNixos = mkNixos;
      nixosModules.loom-native-webdav = ./nix/modules/loom-native-webdav.nix;
      nixosModules.loom-morathustra = import ./nix/modules/loom-morathustra.nix;
      # Same module and one selected runtime, not a second gateway definition.
      nixosModules.loom-mina = import ./nix/modules/loom-morathustra.nix;
      nixosModules.loom-service-manager = import ./nix/modules/loom-service-manager.nix;
      nixosModules.loom-notes-workspace = import ./nix/modules/loom-notes-workspace.nix;
      nixosModules.loom-restore-authority = import ./nix/modules/loom-restore-authority.nix;

      nixosConfigurations = {
        dev-utm = mkNixos {
          system = "aarch64-linux";
          modules = [
            ./nix/hosts/dev-utm/configuration.nix
          ];
        };

        production-placeholder = mkNixos {
          system = "x86_64-linux";
          modules = [
            ./nix/hosts/production-placeholder/configuration.nix
          ];
        };

        hardware-main = mkNixos {
          system = "x86_64-linux";
          modules = [
            ./nix/hosts/hardware-main/configuration.nix
          ];
        };
      };

      devShells = forEachSystem (
        { system, pkgs }:
        {
          default = pkgs.mkShell {
            packages = with pkgs; [
              git
              nixpkgs-security.legacyPackages.${system}.go_1_27
              openssh
              poppler-utils
              rsync
            ];
          };
        }
      );
    };
}
