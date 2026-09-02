package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// relver is the release workflow's gate. Its exit status is the whole
// contract, so the test runs the real binary rather than calling
// IsRelease — which would prove only that the predicate agrees with
// itself and nothing about what the workflow actually executes.
func TestRelverExitStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	bin := filepath.Join(t.TempDir(), "relver")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	for _, tc := range []struct {
		args []string
		want int
		why  string
	}{
		{[]string{"0.4.0"}, 0, "a plain release version"},
		{[]string{"1.0.0"}, 0, "a plain release version"},

		{[]string{"v0.4.0"}, 1, "a tag, not a version — the workflow strips the v"},
		{[]string{"0.4.0-rc1"}, 1, "cux publishes no pre-releases (§34)"},
		{[]string{"2.0.0-rc1"}, 1, "the stray tag this gate exists for"},
		{[]string{"0.4.0+build7"}, 1, "build metadata"},
		{[]string{"0.0.0-dev"}, 1, "the dev default must never be publishable"},
		{[]string{"0.4"}, 1, "not three components"},
		{[]string{""}, 1, "empty"},
		{[]string{}, 2, "usage error is distinct from a rejected version"},
		{[]string{"0.4.0", "extra"}, 2, "usage error"},
	} {
		got := 0
		if err := exec.Command(bin, tc.args...).Run(); err != nil {
			var ee *exec.ExitError
			if !asExitError(err, &ee) {
				t.Fatalf("%v: %v", tc.args, err)
			}
			got = ee.ExitCode()
		}
		if got != tc.want {
			t.Errorf("relver %v exited %d, want %d (%s)", tc.args, got, tc.want, tc.why)
		}
	}
}

func asExitError(err error, out **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*out = ee
		return true
	}
	return false
}

// The gate only protects anything if the workflow runs it, and if the
// build waits for it. Either half missing and a v2.0.0-rc1 tag publishes.
func TestTheReleaseWorkflowRunsTheGate(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("reading release workflow: %v", err)
	}
	s := string(b)
	if !strings.Contains(s, "go run ./scripts/relver") {
		t.Error("release.yml does not run scripts/relver, so the tag glob `v*` is " +
			"the only thing deciding what may be published")
	}
	if !strings.Contains(s, "needs: [guard,") {
		t.Error("the build job does not depend on the guard job, so a rejected " +
			"version would still be built and published")
	}
}
