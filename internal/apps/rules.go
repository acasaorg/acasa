package apps

import (
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const (
	appData = "APP_DATA"
)

var variable = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}`)

// checkText looks at the file as the author wrote it.
func checkText(doc *yaml.Node, app App) error {
	return walk(doc, "", fromCatalogue, func(at string, n *yaml.Node) error {
		switch at {
		case "services.*.environment":
			if n.Kind != yaml.MappingNode { // in a list, a variable could become part of a name
				return refuse("variable", "environment has to be a map, in line %d", n.Line)
			}
		case "services.*.environment.*":
			if n.ShortTag() == "!!null" { // Compose would take it from its own environment
				return refuse("variable", "a variable has no value, in line %d", n.Line)
			}
		}
		if n.Kind != yaml.ScalarNode {
			return nil
		}
		return checkDollars(at, n, app.Values)
	})
}

// checkDollars accepts $$ for a plain $, and exactly ${NAME} in its place.
func checkDollars(at string, n *yaml.Node, values map[string]string) error {
	rest := n.Value
	for {
		i := strings.IndexByte(rest, '$')
		if i < 0 {
			return nil
		}
		rest = rest[i:]
		if strings.HasPrefix(rest, "$$") {
			rest = rest[2:]
			continue
		}
		found := variable.FindStringSubmatch(rest)
		if found == nil {
			return refuse("variable", "write $$ for a $, in line %d", n.Line)
		}
		if _, ok := values[found[1]]; !ok || found[1] == appData || at != "services.*.environment.*" {
			return refuse("variable", "%s isn't allowed here, in line %d", found[0], n.Line)
		}
		rest = rest[len(found[0]):]
	}
}

// checkProject looks at what compose-go understood, which is what would run.
func checkProject(p *types.Project, app App) error {
	if len(p.Services) == 0 {
		return refuse("compose", "there are no services")
	}
	for name, s := range p.Services {
		excused := func(kind string) bool { return slices.Contains(app.Exceptions, Exception{Service: name, Kind: kind}) }
		if s.Privileged && !excused("privileged") {
			return refuse("exception", "%q wants all rights, and app.yaml has no exception", name)
		}
		if s.NetworkMode != "" && (s.NetworkMode != "host" || !excused("host-network")) {
			return refuse("exception", "%q wants another network, and app.yaml has no exception", name)
		}
	}
	return nil
}
