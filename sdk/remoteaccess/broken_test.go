// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"os"
	"os/exec" //nolint:depguard // starts only this test program again
	"strings"
	"testing"
)

const bugVariable = "ACASA_TEST_PROVIDER_BUG"

// The conformance suite has to notice each of these mistakes, which providers
// have really made. It fails the test that runs it, so it runs in a program of
// its own.
func TestTheSuiteNoticesMistakes(t *testing.T) {
	if bug := os.Getenv(bugVariable); bug != "" {
		runConformance(t, fakeOptions{}, bug)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for bug, where := range map[string]string{
		"believes X-Real-Ip":                         "access_taken_away",
		"passes on X-Client-Ip":                      "addresses_in_headers_of_the_visitor",
		"remembers who had access":                   "access_taken_away",
		"connections survive Unpublish":              "open_connections",
		"connections survive Disconnect":             "open_connections",
		"connections survive another protocol":       "open_connections",
		"lets visitors in after Unpublish":           "open_connections",
		"lets visitors in after Disconnect":          "open_connections",
		"lets visitors in after a failed Unpublish":  "failures/Unpublish",
		"lets visitors in after a failed Disconnect": "failures/Disconnect",
		"lets visitors in after a failed Connect":    "failures/Connect_again",
		"apps are ready while it is off":             "nothing_is_ready_without_Connect",
		"a failed Unpublish is a success":            "failures/Unpublish",
		"forgets an app that it couldn't stop":       "failures/Unpublish",
		"frees the port too early":                   "failures/Unpublish",
		"a failed Disconnect is a success":           "failures/Disconnect",
		"forgets a resource without an answer":       "failures/Publish_without_an_answer",
		"Unpublish never answers":                    "failures/Publish",
		// Mistakes in the tests of a provider, which would hide others.
		"Visit forgets the headers":   "addresses_in_headers_of_the_visitor",
		"Visit fails with X-Real-Ip":  "addresses_in_headers_of_the_visitor",
		"OtherAddress has no access":  "access_taken_away",
		"OtherAddress belongs to Eve": "access_taken_away",
	} {
		t.Run(bug, func(t *testing.T) {
			t.Parallel()
			only := "^TestTheSuiteNoticesMistakes$/^" + strings.ReplaceAll(where, "/", "$/^") + "$"
			cmd := exec.CommandContext(t.Context(), self, "-test.run="+only)
			cmd.Env = append(os.Environ(), bugVariable+"="+bug)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "--- FAIL: TestTheSuiteNoticesMistakes/"+where) {
				t.Errorf("%s didn't fail: %v\n%s", where, err, out)
			}
		})
	}
}
