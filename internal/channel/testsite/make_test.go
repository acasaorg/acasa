package main

import (
	"os"
	"os/exec" //nolint:depguard // starts only make, which only says what it would do
	"slices"
	"strings"
	"testing"
)

// plan returns what make would do. The environment of a make around this test
// must not count.
func plan(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "make", append([]string{"-n", "-C", "../../.."}, args...)...) //nolint:gosec // texts of this test
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "MAKE") || strings.HasPrefix(v, "MFLAGS=") || strings.HasPrefix(v, "TEST_")
	}), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Everybody can calculate the test key, so a build that trusts it must never look
// like a real release.
func TestABuildWithTheTestKey(t *testing.T) {
	const site, version = "TEST_SITE=http://127.0.0.1:9000", "TEST_VERSION=v99.0.0"
	for _, target := range []string{"release", "programs", "build"} {
		for name, run := range map[string]func() (string, error){
			"as an argument": func() (string, error) { return plan(t, nil, target, site) },
			"from MAKEFLAGS": func() (string, error) { return plan(t, []string{"MAKEFLAGS=" + site}, target) },
		} {
			if out, err := run(); err == nil || !strings.Contains(out, "TEST_VERSION") {
				t.Errorf("%s %s: without a version for tests, it does this: %v\n%s", target, name, err, out)
			}
		}
		if out, err := plan(t, []string{site, version}, target); err != nil || strings.Contains(out, "channel.site") || strings.Contains(out, "v99.0.0") {
			t.Errorf("%s: the environment counts: %v\n%s", target, err, out)
		}
		for name, run := range map[string]func() (string, error){
			"as an argument": func() (string, error) { return plan(t, nil, target, site, version) },
			"from MAKEFLAGS": func() (string, error) { return plan(t, []string{"MAKEFLAGS=" + site + " " + version}, target) },
		} {
			out, err := run()
			if err != nil || !strings.Contains(out, "channel.site=http") || strings.Contains(out, "dist/version") || strings.Contains(out, "-o bin/") {
				t.Errorf("%s %s: it isn't only in the folder for tests: %v\n%s", target, name, err, out)
			}
		}
	}
}
