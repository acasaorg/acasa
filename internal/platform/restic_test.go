package platform

import (
	"bytes"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestTheKeyIsNoArgument(t *testing.T) {
	r := Restic{Repository: "/mnt/a b", Files: "/set", Root: "/root", Key: "SECRET", Args: []string{"backup"}}
	args, err := r.limits("/bin/acasa-restic")
	if err != nil {
		t.Fatal(err)
	}
	if all := append(args, r.arguments("/repository")...); strings.Contains(strings.Join(all, " "), "SECRET") {
		t.Errorf("the key is in %q", all)
	}
	for write, want := range map[bool]string{true: `--property=BindPaths="/mnt/a b":/repository`, false: `--property=BindReadOnlyPaths="/mnt/a b":/repository`} {
		r.Write = write
		if args, _ := r.limits("/bin/acasa-restic"); !slices.Contains(args, want) {
			t.Errorf("write %v: %q", write, args)
		}
	}
}

func TestPathsThatSystemdReadsDifferently(t *testing.T) {
	for _, path := range []string{"relative", "/a:b", `/a"b`, `/a\b`, "/a%n", "/a\nb", "/a$b"} {
		if _, err := (Restic{Repository: path}).limits("/bin/acasa-restic"); err == nil {
			t.Errorf("%q: accepted", path)
		}
	}
}

func TestPipeKeepsTheEndOfTheProblems(t *testing.T) {
	var out bytes.Buffer
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `cat; env >&2; head -c 100000 /dev/zero | tr '\0' x >&2; printf 'the \033[31mend' >&2; exit 12`)
	t.Setenv("ACASA_TEST", "from the test")
	err := pipe(cmd, strings.NewReader("in"), &out)
	var exit *Exit
	if !errors.As(err, &exit) || exit.Code != 12 {
		t.Fatalf("got %v", err)
	}
	if out.String() != "in" || !strings.HasSuffix(exit.Problem, "xthe  [31mend") || len(exit.Problem) > 8<<10 {
		t.Errorf("output %q, problem of %d bytes: %q", out.String(), len(exit.Problem), exit.Problem[max(0, len(exit.Problem)-40):])
	}

	exit = nil
	err = pipe(exec.CommandContext(t.Context(), "sh", "-c", `echo "$ACASA_TEST" >&2; exit 1`), nil, nil)
	if !errors.As(err, &exit) || exit.Problem != "" {
		t.Errorf("the environment got through: %v", err)
	}
}
