package main

import "testing"

func TestParseDigest(t *testing.T) {
	out := "Pushed: ghcr.io/zystem/charts/godepot:0.10.0\nDigest: sha256:" + "8e283455136952d3800d3c8df4e54a4c8e487785640e798ab43b1ca8ec7b67a1\n"
	d, err := parseDigest(out)
	if err != nil || d != "sha256:8e283455136952d3800d3c8df4e54a4c8e487785640e798ab43b1ca8ec7b67a1" {
		t.Fatalf("%q %v", d, err)
	}
	if _, err := parseDigest("Pushed: x\n"); err == nil {
		t.Fatal("no digest was found and no error was given")
	}
	if !versionRe.MatchString("0.10.0") || !versionRe.MatchString("1.0.0-rc.1") || versionRe.MatchString("v1.0.0") || versionRe.MatchString("1.0") {
		t.Fatal("versions")
	}
}
