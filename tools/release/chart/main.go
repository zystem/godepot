// chart packages charts/godepot with the version of the release, pushes it to the registry as an OCI artifact, and signs it keyless with cosign (the identity of the workflow).
// It is called by .github/workflows/release.yml, one call for the step; docs/release.md says how to cut a release and docs/verifying-releases.md how to check the chart.
//
//	go run ./tools/release/chart -version 0.10.0 -owner zystem -out dist
//
// With GITHUB_ACTOR and GITHUB_TOKEN set it logs in to the registry first (the token on the standard input of helm, never as an argument). The digest of what was pushed is written as
// `digest=sha256:…` to the file that GITHUB_OUTPUT names, and printed. -sign=false and -plain-http are for a try against a local registry.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var digestRe = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

// parseDigest is the digest that `helm push` prints last (`Digest: sha256:…`).
func parseDigest(out string) (string, error) {
	all := digestRe.FindAllString(out, -1)
	if len(all) == 0 {
		return "", fmt.Errorf("no digest in the output of helm push:\n%s", out)
	}
	return all[len(all)-1], nil
}

// versionOK says whether text is a version of a release (X.Y.Z, with an optional suffix).
var versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

func run(stdin string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("%s %s: %w\n%s", name, args[0], err, out.String())
	}
	return out.String(), nil
}

func main() {
	version := flag.String("version", "", "the version of the release, without the v (required)")
	owner := flag.String("owner", "", "the owner of the registry namespace, lower case (required)")
	out := flag.String("out", "dist", "the directory the package is written to")
	registry := flag.String("registry", "ghcr.io", "the registry")
	chartDir := flag.String("chart", "charts/godepot", "the directory of the chart")
	sign := flag.Bool("sign", true, "sign what was pushed with cosign")
	plain := flag.Bool("plain-http", false, "talk plain HTTP to the registry (a local one, for a try)")
	flag.Parse()
	if !versionRe.MatchString(*version) || *owner == "" || *owner != strings.ToLower(*owner) {
		fmt.Fprintln(os.Stderr, "chart: -version X.Y.Z and -owner (lower case) are required")
		os.Exit(2)
	}
	if err := do(*version, *owner, *out, *registry, *chartDir, *sign, *plain); err != nil {
		fmt.Fprintln(os.Stderr, "chart:", err)
		os.Exit(1)
	}
}

func do(version, owner, out, registry, chartDir string, sign, plain bool) error {
	if _, err := run("", "helm", "package", chartDir, "--version", version, "--app-version", version, "--destination", out); err != nil {
		return err
	}
	pkg := filepath.Join(out, "godepot-"+version+".tgz")
	if actor, token := os.Getenv("GITHUB_ACTOR"), os.Getenv("GITHUB_TOKEN"); actor != "" && token != "" {
		if _, err := run(token, "helm", "registry", "login", registry, "-u", actor, "--password-stdin"); err != nil {
			return err
		}
	}
	push := []string{"push", pkg, "oci://" + registry + "/" + owner + "/charts"}
	if plain {
		push = append(push, "--plain-http")
	}
	text, err := run("", "helm", push...)
	if err != nil {
		return err
	}
	digest, err := parseDigest(text)
	if err != nil {
		return err
	}
	ref := registry + "/" + owner + "/charts/godepot@" + digest
	if sign {
		if _, err := run("", "cosign", "sign", "--yes", ref); err != nil {
			return err
		}
	}
	fmt.Printf("pushed %s\n", ref)
	if path := os.Getenv("GITHUB_OUTPUT"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := fmt.Fprintf(f, "digest=%s\n", digest); err != nil {
			return err
		}
	}
	return nil
}
