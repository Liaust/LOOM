let
  nixpkgsSource = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgs =
    if nixpkgsSource == "" then
      throw "Set NIXPKGS_SOURCE to the local pinned nixpkgs source."
    else
      builtins.toPath nixpkgsSource;
  pkgs = import nixpkgs { system = "x86_64-linux"; };
  package = pkgs.callPackage ../packages/agentgateway.nix { };
  packageOn = system: (import nixpkgs { inherit system; }).callPackage ../packages/agentgateway.nix { };
  fetchMatches =
    source: url: hash:
    source.url == url
    && source.outputHash == hash
    && source.outputHashAlgo == "sha256"
    && source.outputHashMode == "flat";

  checks = {
    pinnedBinary =
      package.version == "1.8.1"
      && fetchMatches package.src
        "https://github.com/agentgateway/agentgateway/releases/download/v1.8.1/agentgateway-linux-amd64"
        "69ed119d794b772eaeab84e7384043a8557c3b336c7a1988284ad682549bb191";
    pinnedNotices =
      fetchMatches package.licenseFile
        "https://raw.githubusercontent.com/agentgateway/agentgateway/b22a72a024a29699b559ea8df2deb32c7bcb4ccf/LICENSE"
        "3b1ee5b1e14fda40515c18ec2f0796d632e65a20b2aca8f017c654bc26ca77bd"
      && fetchMatches package.poolLicenseFile
        "https://raw.githubusercontent.com/agentgateway/agentgateway/b22a72a024a29699b559ea8df2deb32c7bcb4ccf/crates/pool/LICENSE"
        "9e0a97848ea543aef745c98e84fde696a9a3e0735538f6daefdd3cb1942effc1";
    keepsStaticExecutable =
      package.dontUnpack
      && package.dontPatchELF
      && package.dontStrip
      && package.meta.mainProgram == "agentgateway"
      && package.buildInputs == [ ]
      && package.nativeBuildInputs == [ pkgs.binutils ];
    rejectsOtherPlatforms =
      package.meta.platforms == [ "x86_64-linux" ]
      && !(builtins.tryEval (packageOn "aarch64-linux")).success
      && !(builtins.tryEval (packageOn "aarch64-darwin")).success;
  };
in
builtins.mapAttrs (name: passed: if passed then true else throw "agentgateway package check failed: ${name}") checks
