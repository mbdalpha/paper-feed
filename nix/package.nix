{ lib, buildGoModule }:

buildGoModule (finalAttrs: {
  pname = "paperfeed";
  version = "0.1.0";

  # The tests validate docs/examples, the contract's example catalog, alongside the server's output.
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../server
      ../docs/examples
    ];
  };
  modRoot = "server";
  vendorHash = "sha256-3lnMFY1aooGgJlvnER+wRzp/L4W00RQEl7kCbwNnWIo=";

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${finalAttrs.version}"
  ];

  preCheck = ''
    go vet ./...
  '';

  meta = {
    description = "Collects papers for configured topics, rates them with an LLM and publishes a static catalog";
    mainProgram = "paperfeed";
    platforms = lib.platforms.unix;
  };
})
