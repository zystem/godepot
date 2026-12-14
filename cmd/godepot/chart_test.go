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

// The Pods of the chart do not take the Services of the namespace as environment variables. The Service of the chart is named godepot, so Kubernetes would give every Pod of the namespace
// (the Pods of the chart too, were the setting not made by the chart itself) the variable GODEPOT_PORT=tcp://IP:18100, and the program reads GODEPOT_PORT as its port: "the settings are not right"
// (seen 2026-12-14 in a Pod of our own in a cluster; docs/install-kubernetes.md).
func TestThePodsOfTheChartIgnoreServiceLinks(t *testing.T) {
	tpl, err := os.ReadFile("../../charts/godepot/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s+enableServiceLinks: false\s*$`).Match(tpl) {
		t.Error("charts/godepot/templates/deployment.yaml has no `enableServiceLinks: false`: the Service of godepot would put GODEPOT_PORT=tcp://... into the environment of the Pods")
	}
}
