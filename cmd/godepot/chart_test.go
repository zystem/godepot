package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every setting that the program reads has its place in the chart (charts/godepot), or is named here with the reason it has none. A new setting without either fails this test.
func TestEverySettingIsInTheChart(t *testing.T) {
	cfg, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := os.ReadFile("../../charts/godepot/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// the names that are not in the template by their own name
	notInTheChart := map[string]string{
		"GODEPOT_CRED_":  "the passwords of upstreams and of the directory: the chart's env and envFrom carry them (docs/secrets.md)",
		"GODEPOT_CRED_*": "the same",
	}
	names := regexp.MustCompile(`GODEPOT_[A-Z0-9_*]+`).FindAllString(string(cfg), -1)
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if _, ok := notInTheChart[n]; ok && notInTheChart[n] != "" {
			continue
		}
		if !strings.Contains(string(tpl), n) {
			t.Errorf("%s is a setting of the program and is not in charts/godepot/templates/deployment.yaml: add it to the chart (values.yaml and the template), or name it in notInTheChart with the reason", n)
		}
	}
	if len(seen) < 15 {
		t.Fatalf("only %d settings found in config.go: the pattern no longer matches it", len(seen))
	}
}
