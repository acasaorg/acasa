// Package apps checks the Compose file of an app before anything runs, because
// such a file can take over the server. docs/architecture/apps.md has the rules.
package apps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

// An app has a few services in less than 1 KB. compose-go walks every way through
// depends_on, and nothing stops it, so a few KB could keep it busy for hours.
const (
	maxFile      = 32 << 10
	maxWritten   = 1 << 20 // values and the long form make it larger
	maxServices  = 16
	maxNeeds     = 32  // entries of depends_on in the whole file
	maxVariables = 256 // in the whole file

	maxText = 300 // characters of a refusal
)

// App is what the check has to know besides the Compose file.
type App struct {
	ID     string
	Folder string // the app's own folder on the server, chosen by acasa-hostd

	// ServerPorts are the ports that this server uses itself: those of acasa and SSH,
	// of remote access, such as 51820/udp for WireGuard, and those of the web pages of
	// other apps. They can be changed, so acasa-hostd looks them up before each check.
	ServerPorts []uint16

	// From the app.yaml in the list, except for Web.Host.
	Data  []string // folders inside Folder
	Web   Web
	Ports []Port

	// Values are the only variables besides ${APP_DATA}. They may stand in values
	// of environment, and nowhere else: everybody on the server can see a command.
	Values map[string]string
}

// Refusal says why a file is refused. The text can repeat a part of the file.
type Refusal struct {
	Code string // see testdata/cases.yaml. "app" and "folder" are a mistake on this server, not in the file
	Text string
}

func (r *Refusal) Error() string { return "the app is refused (" + r.Code + "): " + r.Text }

func refuse(code, format string, args ...any) error {
	text := fmt.Sprintf(format, args...)
	if long := []rune(text); len(long) > maxText {
		text = string(long[:maxText]) + "…"
	}
	return &Refusal{Code: code, Text: text}
}

// The fields that an app may use. tools/check.ts in acasa-apps has the same list.
// A new one is a change to the root boundary.
var fromCatalogue = strings.Fields(`services services.*
	services.*.command services.*.depends_on services.*.depends_on.* services.*.depends_on.*.condition
	services.*.depends_on.*.required services.*.entrypoint services.*.environment services.*.environment.*
	services.*.expose services.*.healthcheck services.*.healthcheck.interval services.*.healthcheck.retries
	services.*.healthcheck.start_period services.*.healthcheck.test services.*.healthcheck.timeout
	services.*.image services.*.init services.*.labels services.*.labels.* services.*.network_mode
	services.*.privileged services.*.read_only services.*.restart services.*.shm_size
	services.*.stop_grace_period services.*.tmpfs services.*.user services.*.volumes`)

// What compose-go and this package add to it.
var added = strings.Fields(`name networks networks.default networks.default.name
	services.*.networks services.*.networks.default
	services.*.ports.host_ip services.*.ports.mode services.*.ports services.*.ports.protocol
	services.*.ports.published services.*.ports.target
	services.*.volumes.bind services.*.volumes.bind.create_host_path services.*.volumes.read_only
	services.*.volumes.source services.*.volumes.target services.*.volumes.type`)

var appID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Check returns the file that Compose may run, or a *Refusal. It touches no disk,
// so CheckFolders comes before every start.
func Check(ctx context.Context, file []byte, app App) ([]byte, error) {
	if len(app.ID) > 63 || !appID.MatchString(app.ID) {
		return nil, refuse("app", "%q is no app ID", app.ID)
	}
	if err := checkFolder(app.Folder); err != nil {
		return nil, err
	}
	doc, err := parse(file, maxFile)
	if err != nil {
		return nil, err
	}
	if err := checkText(doc, app); err != nil {
		return nil, err
	}

	values := map[string]string{appData: app.Folder}
	for name, value := range app.Values {
		values[name] = value
	}
	project, err := load(ctx, Project(app.ID), file, values)
	if err != nil {
		if len(app.Values) > 0 { // the text could repeat a secret
			return nil, refuse("compose", "compose-go can't read it")
		}
		return nil, refuse("compose", "%v", err)
	}
	if err := checkProject(project, app); err != nil {
		return nil, err
	}
	if err := publish(project, app); err != nil {
		return nil, err
	}
	return write(ctx, project, Project(app.ID))
}

// Project is the name of an app for Compose, and the start of the names of its
// containers and its network. Without our own start, Compose would take over
// somebody's own project with the name of an app.
func Project(id string) string { return "acasa-" + id }

// write makes a file that Compose reads as exactly this project.
func write(ctx context.Context, project *types.Project, name string) ([]byte, error) {
	checked, err := project.MarshalYAML()
	if err != nil {
		return nil, err
	}
	doc, err := parse(checked, maxWritten)
	if err != nil {
		return nil, err
	}
	if err := walk(doc, "", slices.Concat(fromCatalogue, added), func(string, *yaml.Node) error { return nil }); err != nil {
		return nil, err
	}
	doubleDollars(doc)
	file, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	again, err := load(ctx, name, file, nil)
	if err != nil {
		return nil, refuse("meaning", "compose-go can't read its own result")
	}
	text, err := again.MarshalYAML()
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(checked, text) {
		return nil, refuse("meaning", "the written file means something else")
	}
	return file, nil
}

func parse(file []byte, limit int) (*yaml.Node, error) {
	if len(file) > limit {
		return nil, refuse("limit", "the file is larger than %d bytes", limit)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(file))
	var doc, second yaml.Node
	if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, refuse("field", "the file is empty")
	} else if err != nil {
		return nil, refuse("yaml", "%v", err)
	}
	if err := decoder.Decode(&second); !errors.Is(err, io.EOF) { // compose-go would merge it in
		return nil, refuse("yaml", "there is more than one document")
	}
	return &doc, nil
}

// load reads the file with compose-go. It knows only these values, never the
// environment of this program.
func load(ctx context.Context, name string, file []byte, values map[string]string) (*types.Project, error) {
	var unknown error
	project, err := loader.LoadWithContext(ctx, types.ConfigDetails{
		WorkingDir:  "/nonexistent",
		ConfigFiles: []types.ConfigFile{{Filename: "compose.yaml", Content: file}},
		Environment: types.Mapping{},
	}, func(o *loader.Options) {
		o.SetProjectName(name, true)
		o.SkipInclude, o.SkipExtends, o.SkipResolveLabels = true, true, true
		o.Interpolate.LookupValue = func(variable string) (string, bool) {
			value, ok := values[variable]
			if !ok {
				unknown = fmt.Errorf("nothing defines the variable %q", variable)
			}
			return value, ok
		}
	})
	return project, errors.Join(err, unknown)
}

var plainTags = []string{"", "!!map", "!!seq", "!!str", "!!int", "!!float", "!!bool", "!!null"}

// walk refuses every field that isn't in the list, and every part of YAML with
// which a file could look different from what it means. It calls visit with each
// value. Lists don't show in the path.
func walk(n *yaml.Node, at string, fields []string, visit func(at string, n *yaml.Node) error) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return refuse("yaml", "anchors and aliases aren't allowed, in line %d", n.Line)
	}
	if !slices.Contains(plainTags, n.ShortTag()) {
		return refuse("yaml", "the type %s isn't allowed, in line %d. Is a pair of quotes missing?", n.ShortTag(), n.Line)
	}
	if err := visit(at, n); err != nil {
		return err
	}
	if n.Kind != yaml.MappingNode {
		for _, c := range n.Content {
			if err := walk(c, at, fields, visit); err != nil {
				return err
			}
		}
		return nil
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Anchor != "" || key.Value == "<<" || !slices.Contains(plainTags, key.ShortTag()) {
			return refuse("yaml", "a name has to be plain text, in line %d", key.Line)
		}
		if seen[key.Value] {
			return refuse("yaml", "%q is there twice, in line %d", key.Value, key.Line)
		}
		seen[key.Value] = true
		next := strings.TrimPrefix(at+"."+key.Value, ".")
		if strings.Contains(key.Value, ".") || !slices.Contains(fields, next) {
			next = strings.TrimPrefix(at+".*", ".")
		}
		if !slices.Contains(fields, next) {
			return refuse("field", "%q isn't allowed, in line %d", key.Value, key.Line)
		}
		if strings.Contains(key.Value, "$") {
			return refuse("variable", "a name can't contain a $, in line %d", key.Line)
		}
		if err := walk(value, next, fields, visit); err != nil {
			return err
		}
	}
	return nil
}

// doubleDollars keeps Compose from replacing variables a second time. It doesn't
// look for them in names.
func doubleDollars(n *yaml.Node) {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue
		}
		if c.Kind == yaml.ScalarNode {
			c.Value = strings.ReplaceAll(c.Value, "$", "$$")
		}
		doubleDollars(c)
	}
}
