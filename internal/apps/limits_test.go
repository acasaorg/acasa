package apps

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Far more than the slowest accepted file needs, and far less than the hours
// that a file without limits can take. So a slow computer doesn't fail here.
const patience = 30 * time.Second

func inTime(t *testing.T, compose string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := Check(t.Context(), []byte(compose), example())
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(patience):
		t.Fatal("the check is still busy")
		return nil
	}
}

// layers makes services that each need both services of the layer before. Each
// layer doubles the ways through them, and compose-go walks every one.
func layers(count int) string {
	var b strings.Builder
	b.WriteString("services:\n  app: {image: \"" + image + "\"}\n")
	for i := range count {
		for _, side := range []string{"a", "b"} {
			fmt.Fprintf(&b, "  %s%d: {image: \"%s\"", side, i, image)
			if i > 0 {
				fmt.Fprintf(&b, ", depends_on: [a%d, b%d]", i-1, i-1)
			}
			b.WriteString("}\n")
		}
	}
	return b.String()
}

func TestSmallFileCantBlockTheCheck(t *testing.T) {
	if err := inTime(t, layers(30)); code(err) != "limit" {
		t.Errorf("61 services: got %v", err)
	}
	// The slowest shape that every limit allows, filled up to the largest file.
	file := layers(7)
	var variables strings.Builder
	for i := range maxVariables {
		fmt.Fprintf(&variables, "V%d: \"%s\", ", i, strings.Repeat("$$", 48))
	}
	file = strings.Replace(file, "\"}\n", "\", environment: {"+variables.String()+"}}\n", 1)
	if len(file) > maxFile {
		t.Fatalf("the file has %d bytes", len(file))
	}
	if err := inTime(t, file); err != nil {
		t.Errorf("the largest file: %v", err)
	}
}

func TestLimits(t *testing.T) {
	head := "services: {app: {image: \"" + image + "\""
	variables := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "V%d: x, ", i)
		}
		return head + ", environment: {" + b.String() + "}}}"
	}
	services := func(n int) string {
		var b strings.Builder
		for i := range n - 1 {
			fmt.Fprintf(&b, ", s%d: {image: \"%s\"}", i, image)
		}
		return head + "}" + b.String() + "}"
	}
	needs := func(n int, entry string) string { // spread over services, in the long or short form
		var b strings.Builder
		b.WriteString(head + "}")
		for i := range 8 {
			fmt.Fprintf(&b, ", t%d: {image: \"%s\"}", i, image)
		}
		for s := 0; n > 0; s++ {
			var list []string
			for i := 0; i < 8 && n > 0; i, n = i+1, n-1 {
				list = append(list, fmt.Sprintf(entry, i))
			}
			all := "[" + strings.Join(list, ", ") + "]"
			if strings.Contains(entry, ":") {
				all = "{" + strings.Join(list, ", ") + "}"
			}
			fmt.Fprintf(&b, ", s%d: {image: \"%s\", depends_on: %s}", s, image, all)
		}
		return b.String() + "}"
	}
	long := "t%d: {condition: service_started}"
	memory := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "\"/t%d:size=256m\", ", i)
		}
		return head + ", tmpfs: [" + b.String() + "]}}"
	}
	size := func(n int) string {
		file := head + "}} #"
		return file + strings.Repeat("x", n-len(file))
	}
	for _, c := range []struct{ name, file, want string }{
		{"the most services", services(maxServices), ""},
		{"one more service", services(maxServices + 1), "limit"},
		{"the most dependencies", needs(maxNeeds, "t%d"), ""},
		{"one more dependency", needs(maxNeeds+1, "t%d"), "limit"},
		{"the most dependencies, in the long form", needs(maxNeeds, long), ""},
		{"one more dependency, in the long form", needs(maxNeeds+1, long), "limit"},
		{"the most variables", variables(maxVariables), ""},
		{"one more variable", variables(maxVariables + 1), "limit"},
		{"the largest file", size(maxFile), ""},
		{"one more byte", size(maxFile + 1), "limit"},
		{"the most memory", memory(4), ""},
		{"more memory in small parts", memory(5), "memory"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := inTime(t, c.file); code(err) != c.want {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
	// Shared memory counts too, over all services.
	shared := head + ", shm_size: 512m}, a: {image: \"" + image + "\", shm_size: 512m}"
	if err := inTime(t, shared+"}"); err != nil {
		t.Error(err)
	}
	if err := inTime(t, shared+", b: {image: \""+image+"\", tmpfs: [\"/t:size=1\"]}}"); code(err) != "memory" {
		t.Errorf("got %v", err)
	}
}

// A long value of acasa-hostd can make the written file larger than any app needs.
func TestWrittenFileHasALimit(t *testing.T) {
	app := example()
	app.Values = map[string]string{"SECRET_DB": strings.Repeat("x", maxWritten)}
	_, err := Check(t.Context(), []byte("services: {app: {image: \""+image+"\", environment: {A: \"${SECRET_DB}\"}}}"), app)
	if code(err) != "limit" {
		t.Errorf("got %.200v", err)
	}
}

// A long name in the file doesn't make a long message.
func TestRefusalIsShort(t *testing.T) {
	_, err := Check(t.Context(), []byte("{"+strings.Repeat("é", 10_000)+": 1}"), example())
	if code(err) != "field" || len([]rune(err.Error())) > maxText+50 {
		t.Errorf("got %d characters", len([]rune(err.Error())))
	}
}
