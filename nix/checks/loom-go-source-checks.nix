{ root ? ../.., system ? "aarch64-darwin", checkContents ? false, fixtures ? null }:

let
  nixpkgsSource = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgsPath =
    if nixpkgsSource == "" then
      throw "Set NIXPKGS_SOURCE to the locally available locked Nixpkgs source."
    else
      /. + nixpkgsSource;
  lib = import (nixpkgsPath + "/lib");
  select = sourceRoot: import ../lib/loom-go-source.nix { inherit lib; root = sourceRoot; };
  source = toString (select root);

  packagesFor = sourceRoot: ((import (sourceRoot + "/flake.nix")).outputs {
    nixpkgs = { inherit lib; outPath = nixpkgsPath; };
    # Evaluate only source and package roots with the local pin. No builder runs.
    nixpkgs-security = nixpkgsPath;
    self = null;
    hermes-upstream = null;
    hermes-runtime-upstream = null;
    basecamp-upstream = null;
  }).packages.${system};
  packages = packagesFor root;
  packageRoots = {
    loom = [ "cmd/loom" "cmd/loom-notes-dedup" ];
    loom-application-launcher = [ "cmd/loom-application-launcher" ];
    loom-mcp = [ "cmd/loom-mcp" ];
    loom-mini-dashboard = [ "cmd/loom-mini-dashboard" ];
    loom-node-agent = [ "cmd/loom-node-agent" ];
    loom-project-preparation = [ "cmd/loom-project-preparation" ];
    loom-restore-authority = [ "cmd/loom-restore-authority" ];
    loom-service-fixture = [ "cmd/loom-service-fixture" ];
    loom-service-manager = [ "cmd/loom-service-manager" ];
    loomd = [ "cmd/loomd" ];
  };
  hasPath = relative: builtins.pathExists (source + "/${relative}");
  goPackage = package: package.goPackage or package;

  # With --read-write-mode the evaluator can inspect the selected source.
  checks = {
    sharedPackageSource = lib.all (name:
      let package = packages.${name};
      in toString package.src == source
        && toString (goPackage package).src == source
        && package.subPackages == packageRoots.${name}
        && (goPackage package).subPackages == packageRoots.${name}
    ) (builtins.attrNames packageRoots);
    onlyCoreAndCliAssembleAssets = lib.all (name:
      (packages.${name} ? goPackage) == lib.elem name [ "loom" "loomd" ]
    ) (builtins.attrNames packageRoots);
    stableStoreName = lib.hasSuffix "-source" source;
  } // lib.optionalAttrs checkContents {
    commandRootsPresent = lib.all (dir: hasPath "${dir}/main.go")
      (lib.concatLists (builtins.attrValues packageRoots));
    embeddedInputsPresent = lib.all hasPath [
      "go.mod"
      "go.sum"
      "internal/minidashboard/web/fonts/LICENSE.txt"
      "internal/projectcontracts/project_development_pack/templates/.project/STATE.md"
      "internal/projectcontracts/repo_development_pack/templates/.repo/README.md"
      "internal/provenance/migrations/001_initial.sql"
      "tests/acceptance/project_dx/cold_cases.json"
    ];
    unrelatedPathsExcluded = !(lib.any hasPath [
      ".git"
      ".loom-acceptance"
      ".project"
      "modules/workspace-electron"
      "modules/workspace-mobile"
      "modules/notes-workspace-client"
      "nix/hosts"
      "migrations"
      "docs"
      "ai-loom-pack"
    ]);
  } // lib.optionalAttrs (fixtures != null) (
    let
      # Use full package expressions so comparisons include the installed
      # outputs and can catch a reference to the surrounding source snapshot.
      fixture = variant:
        let variantPackages = packagesFor (builtins.path {
          path = fixtures + "/${variant}";
          name = "loom-package-fixture";
        });
        in {
          source = toString variantPackages.loom.src;
          builds = lib.mapAttrs (name: _: (goPackage variantPackages.${name}).drvPath) packageRoots;
          outputs = lib.mapAttrs (name: _: variantPackages.${name}.drvPath) packageRoots;
        };
      baseline = fixture "baseline";
      changedOutputs = candidate: builtins.attrNames (lib.filterAttrs
        (name: drvPath: drvPath != baseline.outputs.${name}) candidate.outputs);
      assetChange = variant: outputs:
        let candidate = fixture variant;
        in candidate.source == baseline.source
          && candidate.builds == baseline.builds
          && changedOutputs candidate == outputs;
      goChanged = fixture "go";
    in {
      metadataAndNotesAssetsLeavePackagesUnchanged = fixture "metadata" == baseline;
      changedGoChangesDaemonBuild = goChanged.source != baseline.source
        && goChanged.builds.loomd != baseline.builds.loomd
        && goChanged.outputs.loomd != baseline.outputs.loomd;
      changedEmbedChangesSource = (fixture "embed").source != baseline.source;
      changedPackChangesOnlyCliDelivery = assetChange "pack" [ "loom" ];
      changedDocsChangeOnlyCliDelivery = assetChange "docs" [ "loom" ];
      changedMigrationChangesOnlyCoreDelivery = assetChange "sql" [ "loom" "loomd" ];
    }
  );
  failures = builtins.attrNames (lib.filterAttrs (_: passed: !passed) checks);
in
assert lib.assertMsg (failures == [ ]) "Go source checks failed: ${lib.concatStringsSep ", " failures}";
{ inherit source packageRoots checks; }
