package eval

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadCases(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{dir, filepath.Join(dir, "missing")} {
		if _, err := LoadCases(d); err == nil {
			t.Fatal("accepted empty or missing directory")
		}
	}
	const base = "synthetic: true\nname: c\nfixture: f\nplanner: {runbook: r}\n"
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"[", "name: x", "synthetic: true", base, base + "assert: [{unknown: {}}]", base + "assert: [{diagnosis: {}, max_steps: {}}]", base + "expect: {assertion_fails: other}", base + "expect: {assertion_fails: evidence_resolves}"} {
		write("b.yml", bad)
		if _, err := LoadCases(dir); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	write("b.yml", base+"expect: {assertion_fails: evidence_resolves, obs_id: obs_9999}")
	write("a.yaml", base+"budget: {max_wall_ms: 5}\nassert: [{max_steps: {at_most: 2}}]")
	write("ignore.txt", "bad")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases, err := LoadCases(dir)
	if err != nil || len(cases) != 2 || cases[0].Assert[0].Args["at_most"] != 2 || cases[0].Budget.MaxWall != 5*time.Millisecond || cases[1].Expect.ObsID != "obs_9999" {
		t.Fatalf("%+v %v", cases, err)
	}
}
