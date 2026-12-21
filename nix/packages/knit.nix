{
  buildGoModule,
  dconf,
  grim,
  jujutsu,
  lib,
  makeWrapper,
  quickshell,
}:
buildGoModule {
  pname = "knit";
  version = "0.1.0-dev";

  src = ../../runtime;

  vendorHash = null;
  subPackages = ["cmd/knit"];

  checkPhase = ''
    runHook preCheck
    go test -v ./...
    runHook postCheck
  '';

  nativeBuildInputs = [makeWrapper];

  postInstall = ''
    wrapProgram "$out/bin/knit" \
      --suffix PATH : "${lib.makeBinPath [
      dconf
      grim
      jujutsu
      quickshell
    ]}"
  '';

  meta = with lib; {
    description = "Runtime CLI for the knit desktop";
    license = licenses.gpl3Only;
    mainProgram = "knit";
    platforms = platforms.linux;
  };
}
