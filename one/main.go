// Throwaway: spike 1. Checks a Compose file against a fixed list of fields, resolves it,
// and confirms that the written file means the same when it is read again.
//
// usage: guard <in.yaml> <out.yaml>
package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/loader"
	"go.yaml.in/yaml/v4"
)

// Everything that isn't here is refused. "*" stands for a name that the app chooses.
var allowed = strings.Fields(`
name services services.* networks networks.* networks.*.name networks.*.internal networks.*.ipam
volumes volumes.* volumes.*.name
services.*.image services.*.command services.*.entrypoint services.*.environment services.*.environment.*
services.*.labels services.*.labels.* services.*.depends_on services.*.depends_on.* services.*.depends_on.*.condition
services.*.depends_on.*.required services.*.healthcheck services.*.healthcheck.test services.*.healthcheck.interval
services.*.healthcheck.timeout services.*.healthcheck.retries services.*.healthcheck.start_period
services.*.networks services.*.networks.* services.*.volumes services.*.volumes.type services.*.volumes.source
services.*.volumes.target services.*.volumes.read_only services.*.volumes.volume services.*.volumes.bind
services.*.volumes.bind.create_host_path services.*.restart services.*.user services.*.read_only services.*.tmpfs
services.*.shm_size services.*.stop_grace_period services.*.init services.*.working_dir`)

func load(path string) (string, error) {
	// No environment at all, so a variable that the file needs is an error and never the host's value.
	var missing []string
	lookup := func(o *loader.Options) {
		if o.Interpolate == nil {
			return // compose-go calls this once before its own defaults exist
		}
		o.Interpolate.LookupValue = func(name string) (string, bool) {
			missing = append(missing, name) // the real program looks in the app's settings
			return "", false
		}
	}
	o, err := cli.NewProjectOptions([]string{path}, cli.WithName("demo"), cli.WithResolvedPaths(true), cli.WithLoadOptions(lookup))
	if err != nil {
		return "", err
	}
	p, err := o.LoadProject(context.Background())
	if err != nil {
		return "", err
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("no setting called %s", strings.Join(missing, ", "))
	}
	y, err := p.MarshalYAML()
	return string(y), err
}

func check(n *yaml.Node, at string) (bad []string) {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			bad = append(bad, check(c, at)...)
		}
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			next := strings.TrimPrefix(at+"."+key.Value, ".")
			if !slices.Contains(allowed, next) {
				next = strings.TrimPrefix(at+".*", ".")
				if !slices.Contains(allowed, next) {
					bad = append(bad, strings.TrimPrefix(at+"."+key.Value, "."))
					continue
				}
			}
			if at == "services.*.environment" && value.Tag == "!!null" {
				bad = append(bad, "environment "+key.Value+" has no value")
			}
			bad = append(bad, check(value, next)...)
		}
	}
	return bad
}

func double(n *yaml.Node) {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue // Compose doesn't replace variables in names
		}
		if c.Kind == yaml.ScalarNode {
			c.Value = strings.ReplaceAll(c.Value, "$", "$$")
		}
		double(c)
	}
}

func parse(path string) (*yaml.Node, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	return &doc, yaml.Unmarshal(raw, &doc)
}

func run(in, out string) error {
	// The original is checked too, because resolving can hide where something came from.
	original, err := parse(in)
	if err != nil {
		return err
	}
	bad := check(original, "")
	first, err := load(in)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(first), &doc); err != nil {
		return err
	}
	for _, b := range check(&doc, "") {
		if !slices.Contains(bad, b) {
			bad = append(bad, b)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("not allowed: %s", strings.Join(bad, ", "))
	}
	double(&doc)
	text, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, text, 0o600); err != nil {
		return err
	}
	second, err := load(out)
	if err != nil {
		return err
	}
	if first != second {
		return fmt.Errorf("the written file means something else")
	}
	return nil
}

func main() {
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Println("refused:", err)
		os.Exit(1)
	}
	fmt.Println("accepted")
}
