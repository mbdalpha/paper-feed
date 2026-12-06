# Tailcat's own release binary, pinned by the SHA256 GitHub lists for each release file. The
# pinned nixpkgs carries no tailcat.
{
  lib,
  stdenvNoCC,
  fetchurl,
}:

let
  version = "0.8.0";
  releases = {
    x86_64-linux = {
      arch = "amd64";
      sha256 = "46a243659c28249f42702ecad4af136a388d5c8f7a77a7eaaa77f98495d5ba61";
    };
    aarch64-linux = {
      arch = "arm64";
      sha256 = "15146751ae42730c93fa13ebf609c462c8d167bcfda0b67f8f9c337eb4981e99";
    };
  };
  system = stdenvNoCC.hostPlatform.system;
  release = releases.${system} or (throw "tailcat ${version} has no release binary for ${system}");
in
stdenvNoCC.mkDerivation {
  pname = "tailcat";
  inherit version;

  src = fetchurl {
    url = "https://github.com/tailscale/tailcat/releases/download/v${version}/tailcat_${version}_linux_${release.arch}.tar.gz";
    inherit (release) sha256;
  };
  sourceRoot = ".";

  installPhase = ''
    install -Dm755 tailcat $out/bin/tailcat
  '';

  meta = {
    description = "Pipes and serves network connections over Tailscale's data plane, with no account";
    homepage = "https://github.com/tailscale/tailcat";
    license = lib.licenses.bsd3;
    mainProgram = "tailcat";
    platforms = lib.attrNames releases;
    sourceProvenance = [ lib.sourceTypes.binaryNativeCode ];
  };
}
