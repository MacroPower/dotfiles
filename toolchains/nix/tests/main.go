// Integration tests for the [Nix] module.
// `dagger call -m toolchains/nix/tests all` runs every test.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"dagger/tests/internal/dagger"
)

// Tests provides integration tests for the [Nix] module.
type Tests struct{}

// All runs every test that carries +check in parallel.
// [Tests.TestAggregates] fails when a test with that pragma is missing
// here.
func (m *Tests) All(ctx context.Context) error {
	eg, ctx := errgroup.WithContext(ctx)

	eg.Go(m.TestAggregates)
	eg.Go(func() error { return m.TestDependencySnapshot(ctx) })
	eg.Go(func() error { return m.TestProfileCommands(ctx) })
	eg.Go(func() error { return m.TestSbom(ctx) })
	eg.Go(func() error { return m.TestVulnscanCachePragma(ctx) })
	eg.Go(func() error { return m.TestVulnscanDatabaseLocked(ctx) })
	eg.Go(func() error { return m.TestVulnscanEachCall(ctx) })
	eg.Go(func() error { return m.TestVulnscanGrypeFailure(ctx) })
	eg.Go(func() error { return m.TestVulnscanSarif(ctx) })

	err := eg.Wait()
	if err != nil {
		return fmt.Errorf("running the +check tests: %w", err)
	}

	return nil
}

// AllFull runs every test of the module.
// `task toolchains:integration:full` calls it in the test module of
// each toolchain. Every test of this module carries +check, so the
// function calls only [Tests.All]. It must also call each test that
// someone adds without the pragma. [Tests.TestAggregates] fails when
// a test is missing here.
func (m *Tests) AllFull(ctx context.Context) error {
	return m.All(ctx)
}

const (
	// rootModulePath is the path, in the project source, of the root
	// module of the nix toolchain.
	rootModulePath = "toolchains/nix"

	// homeFlake is a flake.nix file whose flake has no inputs. It holds
	// a home-manager configuration for aarch64-linux and one for
	// x86_64-linux, each with the name that [Nix.Sbom] builds on an
	// engine of that system. The activation package of each
	// configuration is a derivation that writes one file and depends on
	// no other store path. So Sbom builds the package without the flake
	// of the repository, and grype matches no CVE to its closure.
	homeFlake = `{
  outputs = _: {
    homeConfigurations = builtins.listToAttrs (
      map
        (system: {
          name = "dev@${system}";
          value.activationPackage = derivation {
            inherit system;
            name = "home-fixture";
            builder = "/bin/sh";
            args = [
              "-c"
              "echo fixture > $out"
            ];
          };
        })
        [
          "aarch64-linux"
          "x86_64-linux"
        ]
    );
  };
}
`

	// validGrypeConfig is a .grype.yaml file that grype parses. It
	// ignores no finding.
	validGrypeConfig = "ignore: []\n"

	// brokenGrypeConfig is a .grype.yaml file that grype cannot parse,
	// because the YAML list of the file has no end.
	brokenGrypeConfig = "ignore: [\n"
)

// sourceFile returns the contents of the file at path in the default
// source of [Nix]. It returns an error when the default source leaves
// out toolchains/ and path is under toolchains/. Each test that reads
// such a path with it therefore fails in that case. Dagger applies the
// ignore list of the source argument only to the default source. A
// source that a test passes to [Nix] therefore cannot show that fault.
func sourceFile(ctx context.Context, path string) (string, error) {
	contents, err := dag.Nix().Source().File(path).Contents(ctx)
	if err != nil {
		return "", fmt.Errorf("reading %s from the project source: %w", path, err)
	}

	return contents, nil
}

// rootGoFiles returns the Go files of the root module of the nix
// toolchain in the default source of [Nix]. It maps the path of each
// file to its contents. It returns an error when the source holds no
// such file, so that a test does not pass because it read no file.
func rootGoFiles(ctx context.Context) (map[string]string, error) {
	pattern := rootModulePath + "/*.go"

	files, err := dag.Nix().Source().Glob(ctx, pattern)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", pattern, err)
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("the project source holds no file that matches %s", pattern)
	}

	goFiles := make(map[string]string, len(files))

	for _, file := range files {
		goFiles[file], err = sourceFile(ctx, file)
		if err != nil {
			return nil, err
		}
	}

	return goFiles, nil
}

// nixWithGrypeConfig returns the [Nix] module whose source holds only
// the flake.nix file homeFlake and a .grype.yaml file with contents.
func nixWithGrypeConfig(contents string) *dagger.Nix {
	return dag.Nix(dagger.NixOpts{
		Source: dag.Directory().
			WithNewFile("flake.nix", homeFlake).
			WithNewFile(".grype.yaml", contents),
	})
}

// ghSnapshot is the subset of the GitHub dependency snapshot format
// needed to validate [Nix.DependencySnapshot] output.
type ghSnapshot struct {
	Manifests map[string]ghManifest `json:"manifests"`
	Job       ghJob                 `json:"job"`
	Detector  ghDetector            `json:"detector"`
	SHA       string                `json:"sha"`
	Ref       string                `json:"ref"`
	Version   int                   `json:"version"`
}

type ghJob struct {
	ID         string `json:"id"`
	Correlator string `json:"correlator"`
	HTMLURL    string `json:"html_url"`
}

type ghDetector struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	URL     string `json:"url"`
}

type ghManifest struct {
	File     *ghManifestFile         `json:"file,omitempty"`
	Resolved map[string]ghDependency `json:"resolved"`
	Name     string                  `json:"name"`
}

type ghManifestFile struct {
	SourceLocation string `json:"source_location"`
}

type ghDependency struct {
	PackageURL   string `json:"package_url"`
	Relationship string `json:"relationship"`
}

// TestDependencySnapshot verifies that [Nix.DependencySnapshot] produces
// valid GitHub dependency submission JSON from the CycloneDX SBOM.
//
// +check
func (m *Tests) TestDependencySnapshot(ctx context.Context) error {
	f := dag.Nix().DependencySnapshot(
		"abc123def456",
		"refs/heads/master",
		"test-correlator",
		"https://github.com/example/repo/actions/runs/1",
	)

	contents, err := f.Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading snapshot: %w", err)
	}

	var snap ghSnapshot

	err = json.Unmarshal([]byte(contents), &snap)
	if err != nil {
		return fmt.Errorf("parsing snapshot JSON: %w", err)
	}

	if snap.Version != 0 {
		return fmt.Errorf("version = %d, want 0", snap.Version)
	}

	if snap.SHA != "abc123def456" {
		return fmt.Errorf("sha = %q, want %q", snap.SHA, "abc123def456")
	}

	if snap.Ref != "refs/heads/master" {
		return fmt.Errorf("ref = %q, want %q", snap.Ref, "refs/heads/master")
	}

	if snap.Job.Correlator != "test-correlator" {
		return fmt.Errorf("correlator = %q, want %q", snap.Job.Correlator, "test-correlator")
	}

	if snap.Detector.Name != "sbomnix" {
		return fmt.Errorf("detector = %q, want %q", snap.Detector.Name, "sbomnix")
	}

	manifest, ok := snap.Manifests["nix-closure"]
	if !ok {
		return fmt.Errorf("missing nix-closure manifest")
	}

	if manifest.File == nil || manifest.File.SourceLocation != "flake.nix" {
		return fmt.Errorf("manifest file source_location should be flake.nix")
	}

	if len(manifest.Resolved) == 0 {
		return fmt.Errorf("expected resolved dependencies, got none")
	}

	for purl, dep := range manifest.Resolved {
		if dep.PackageURL != purl {
			return fmt.Errorf("dependency key %q != package_url %q", purl, dep.PackageURL)
		}

		if dep.Relationship != "direct" {
			return fmt.Errorf("relationship = %q, want %q", dep.Relationship, "direct")
		}
	}

	return nil
}

// TestSbom verifies that [Nix.Sbom] produces valid CycloneDX JSON, and
// that the glibc component of the SBOM carries a version.
//
// +check
func (m *Tests) TestSbom(ctx context.Context) error {
	contents, err := dag.Nix().Sbom().Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading sbom: %w", err)
	}

	var bom struct {
		BOMFormat   string `json:"bomFormat"`
		SpecVersion string `json:"specVersion"`
		Components  []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			Purl    string `json:"purl"`
		} `json:"components"`
	}

	err = json.Unmarshal([]byte(contents), &bom)
	if err != nil {
		return fmt.Errorf("parsing sbom: %w", err)
	}

	if bom.BOMFormat != "CycloneDX" {
		return fmt.Errorf("bomFormat = %q, want %q", bom.BOMFormat, "CycloneDX")
	}

	if len(bom.Components) == 0 {
		return fmt.Errorf("expected components in SBOM, got none")
	}

	// Verify at least some components have purls (sbomnix should produce them).
	purlCount := 0
	glibcHasVersion := false

	for _, c := range bom.Components {
		if c.Purl != "" {
			purlCount++
		}

		if c.Name == "glibc" && c.Version != "" {
			glibcHasVersion = true
		}
	}

	if purlCount == 0 {
		return fmt.Errorf("no components have purls")
	}

	// The closure that [Nix.Sbom] scans holds glibc. The derivation of
	// glibc sets its pname and its version only as structured
	// attributes, which sbomnix reads in 1.8.0 and later. sbomnix 1.7.6
	// names the component glibc-<version> and leaves the version empty,
	// and grype then matches no CVE to the component.
	if !glibcHasVersion {
		return fmt.Errorf("no component has the name glibc and a version")
	}

	return nil
}

// sarifLog is the subset of SARIF v2.1.0 needed to validate
// [Nix.VulnscanSarif] output.
type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name  string      `json:"name"`
	Rules []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID string `json:"id"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Locations []sarifLocation `json:"locations"`
}

type sarifLocation struct {
	PhysicalLocation struct {
		ArtifactLocation struct {
			URI string `json:"uri"`
		} `json:"artifactLocation"`
	} `json:"physicalLocation"`
}

// TestVulnscanSarif verifies that [Nix.VulnscanSarif] produces valid
// SARIF v2.1.0 JSON from the grype scan.
//
// +check
func (m *Tests) TestVulnscanSarif(ctx context.Context) error {
	contents, err := dag.Nix().VulnscanSarif().Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading sarif: %w", err)
	}

	var log sarifLog

	err = json.Unmarshal([]byte(contents), &log)
	if err != nil {
		return fmt.Errorf("parsing sarif JSON: %w", err)
	}

	if log.Schema != "https://docs.oasis-open.org/sarif/sarif/v2.1.0/errata01/os/schemas/sarif-schema-2.1.0.json" {
		return fmt.Errorf("schema = %q, want SARIF v2.1.0 schema", log.Schema)
	}

	if log.Version != "2.1.0" {
		return fmt.Errorf("version = %q, want %q", log.Version, "2.1.0")
	}

	if len(log.Runs) != 1 {
		return fmt.Errorf("runs count = %d, want 1", len(log.Runs))
	}

	run := log.Runs[0]
	if run.Tool.Driver.Name != "grype" {
		return fmt.Errorf("driver name = %q, want %q", run.Tool.Driver.Name, "grype")
	}

	// Do not assert specific CVE counts (they change), but validate structure.
	for i, r := range run.Results {
		if r.RuleID == "" {
			return fmt.Errorf("result[%d] has empty ruleId", i)
		}

		switch r.Level {
		case "error", "warning", "note":
		default:
			return fmt.Errorf("result[%d] level = %q, want error/warning/note", i, r.Level)
		}

		// Verify empty artifact URIs were patched (GitHub rejects empty URIs).
		for _, loc := range r.Locations {
			if loc.PhysicalLocation.ArtifactLocation.URI == "" {
				return fmt.Errorf("result[%d] has empty location URI", i)
			}
		}
	}

	return nil
}

// checkGrypeFailure returns nil when err is the failure of a grype
// command. name is the function of [Nix] that returned err. Dagger
// returns a [dagger.ExecError] for a step whose command exits with a
// status that the step does not accept. So checkGrypeFailure returns
// an error when err is nil or is not an ExecError. It also returns an
// error when the command of the ExecError runs a binary with another
// name than grype.
func checkGrypeFailure(name string, err error) error {
	if err == nil {
		return fmt.Errorf("%s passed a .grype.yaml file that grype cannot parse", name)
	}

	var execErr *dagger.ExecError

	if !errors.As(err, &execErr) || len(execErr.Cmd) == 0 || !strings.HasSuffix(execErr.Cmd[0], "/grype") {
		return fmt.Errorf("%s: want the error of a grype command, got: %w", name, err)
	}

	return nil
}

// TestVulnscanGrypeFailure verifies that [Nix.Vulnscan] and
// [Nix.VulnscanSarif] return the failure of grype as their error. Each
// source of the test holds only the flake.nix file homeFlake and a
// .grype.yaml file. So the test does not build the flake of the
// repository. Vulnscan passes when grype parses the .grype.yaml file.
// When grype cannot parse the file, it exits with status 1 and writes
// no report. Both functions then fail with the error of the grype
// command. The test fails when Vulnscan returns the empty output of
// that command as a report. It also fails when VulnscanSarif returns
// another error, such as the error of a read of the SARIF file, which
// grype did not write.
//
// +check
func (m *Tests) TestVulnscanGrypeFailure(ctx context.Context) error {
	_, err := nixWithGrypeConfig(validGrypeConfig).Vulnscan(ctx)
	if err != nil {
		return fmt.Errorf("scanning with a .grype.yaml file that grype parses: %w", err)
	}

	broken := nixWithGrypeConfig(brokenGrypeConfig)

	_, scanErr := broken.Vulnscan(ctx)

	err = checkGrypeFailure("Vulnscan", scanErr)
	if err != nil {
		return err
	}

	_, sarifErr := broken.VulnscanSarif().Sync(ctx)

	return checkGrypeFailure("VulnscanSarif", sarifErr)
}
