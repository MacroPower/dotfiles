{
  lib,
  buildDotnetGlobalTool,
  dotnetCorePackages,
}:

buildDotnetGlobalTool {
  pname = "photo-cli";
  version = "0.4.1";

  nugetHash = "sha256-eCNlCnHSqpRie80C1ZychCWL9DgXGps3jnHz7uXhyXM=";

  # 0.4.0 targets net10.0; the default dotnet-sdk_8 cannot read the tool layout
  # and aborts with "DotnetToolSettings.xml not found".
  #
  # Both attributes take the -bin builds that Microsoft publishes. nixpkgs
  # builds the plain sdk_10_0 from source (dotnet-vmr). The binary cache
  # often lacks that build after one of its dependencies changes, such as
  # swift on aarch64-darwin. A switch then compiles dotnet for hours.
  dotnet-sdk = dotnetCorePackages.sdk_10_0-bin;
  # buildDotnetGlobalTool defaults dotnet-runtime to its own callPackage
  # argument, the 8.0 runtime, not to a runtime that matches the SDK passed
  # above. The tool targets net10.0, so it needs the 10.0 runtime.
  dotnet-runtime = dotnetCorePackages.runtime_10_0-bin;

  meta = {
    description = "Photo organizer: extract EXIF dates/locations, copy into organized folders";
    homepage = "https://github.com/photo-cli/photo-cli";
    license = lib.licenses.asl20;
    mainProgram = "photo-cli";
  };
}
