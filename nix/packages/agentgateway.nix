{
  binutils,
  fetchurl,
  lib,
  stdenvNoCC,
}:

let
  version = "1.8.1";
  revision = "b22a72a024a29699b559ea8df2deb32c7bcb4ccf";
  repository = "agentgateway/agentgateway";
  release = "https://github.com/${repository}/releases";
  source = "https://raw.githubusercontent.com/${repository}/${revision}";
  platform = stdenvNoCC.hostPlatform.system;
in
if platform != "x86_64-linux" then
  throw "The pinned agentgateway package supports only x86_64-linux (got ${platform})."
else
  stdenvNoCC.mkDerivation {
    pname = "agentgateway";
    inherit version;

    # Published manifest: https://github.com/agentgateway/agentgateway/releases/expanded_assets/v1.8.1
    src = fetchurl {
      url = "${release}/download/v${version}/agentgateway-linux-amd64";
      sha256 = "69ed119d794b772eaeab84e7384043a8557c3b336c7a1988284ad682549bb191";
    };
    licenseFile = fetchurl {
      url = "${source}/LICENSE";
      sha256 = "3b1ee5b1e14fda40515c18ec2f0796d632e65a20b2aca8f017c654bc26ca77bd";
    };
    poolLicenseFile = fetchurl {
      url = "${source}/crates/pool/LICENSE";
      sha256 = "9e0a97848ea543aef745c98e84fde696a9a3e0735538f6daefdd3cb1942effc1";
    };

    nativeBuildInputs = [ binutils ];
    dontUnpack = true;
    dontPatchELF = true;
    dontStrip = true;

    installPhase = ''
      runHook preInstall

      # The release workflow targets x86_64-unknown-linux-musl. The pinned
      # artifact is a static PIE with no interpreter to remap into the store.
      LC_ALL=C readelf --wide --file-header --program-headers --dynamic "$src" > elf-info
      if ! grep -Eq 'Class:[[:space:]]+ELF64$' elf-info ||
         ! grep -Eq 'Machine:[[:space:]]+Advanced Micro Devices X86-64$' elf-info ||
         grep -Eq '^[[:space:]]*INTERP[[:space:]]|\(NEEDED\)' elf-info; then
        echo "Expected the published static x86_64 agentgateway ELF without a loader or shared libraries." >&2
        exit 1
      fi

      install -Dm755 "$src" "$out/bin/agentgateway"
      install -Dm644 "$licenseFile" "$out/share/licenses/agentgateway/LICENSE"
      install -Dm644 "$poolLicenseFile" "$out/share/licenses/agentgateway/pool-LICENSE"
      runHook postInstall
    '';

    meta = {
      description = "Pinned standalone agentgateway release";
      homepage = "https://github.com/${repository}";
      license = [ lib.licenses.asl20 lib.licenses.mit ];
      mainProgram = "agentgateway";
      platforms = [ "x86_64-linux" ];
      sourceProvenance = [ lib.sourceTypes.binaryNativeCode ];
    };
  }
