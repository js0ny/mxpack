{
  lib,
  stdenv,
  buildGoModule,
  installShellFiles,
  versionCheckHook,
}:

buildGoModule (finalAttrs: {
  pname = "mxpack";
  version = "0-unstable-2026-12-12";

  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      ./go.mod
      ./go.sum
      ./cmd
      ./internal
    ];
  };

  vendorHash = "sha256-MPCyPQlFgLd3K3jbtntX+evNbibHZPS+E3Pt4vtF3CM=";

  env.CGO_ENABLED = 0;

  ldflags = [
    "-s"
    "-w"
    "-X github.com/js0ny/mxpack/internal/cli.Version=${finalAttrs.version}"
  ];

  nativeBuildInputs = [ installShellFiles ];

  postInstall = lib.optionalString (stdenv.buildPlatform.canExecute stdenv.hostPlatform) ''
    installShellCompletion --cmd mxpack \
      --bash <($out/bin/mxpack completion bash) \
      --fish <($out/bin/mxpack completion fish) \
      --zsh <($out/bin/mxpack completion zsh)
  '';

  nativeInstallCheckInputs = [ versionCheckHook ];
  doInstallCheck = true;
  versionCheckProgramArg = "version";

  meta = {
    description = "Declarative GitOps CLI for Matrix Image Packs";
    homepage = "https://github.com/js0ny/mxpack";
    license = lib.licenses.mit;
    mainProgram = "mxpack";
  };
})
