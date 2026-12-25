package apps

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const (
	appData      = "APP_DATA"
	dockerSocket = "/var/run/docker.sock"

	maxSharedMemory = 512 << 20
	maxTmpfs        = 256 << 20
)

var (
	dataName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	mount    = regexp.MustCompile(`^(?:\$\{APP_DATA\}/[A-Za-z0-9_-]+|/var/run/docker\.sock):/[^:$]*(?::ro)?$`)
	variable = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}`)
	pinned   = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(:\d+)?/[a-z0-9._/-]+:\w[\w.-]*@sha256:[0-9a-f]{64}$`)
)

// checkText looks at the file as the author wrote it.
func checkText(doc *yaml.Node, app App) error {
	return walk(doc, "", fromCatalogue, func(at string, n *yaml.Node) error {
		switch at {
		case "services.*.volumes":
			// Only the short form: one way to write a folder is easier to check.
			if n.Kind != yaml.SequenceNode && (n.Kind != yaml.ScalarNode || !mount.MatchString(n.Value)) {
				return refuse("volume", "line %d has to look like ${APP_DATA}/folder:/path", n.Line)
			}
			return nil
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
	used := map[string]bool{}
	for name, s := range p.Services {
		excused := func(kind string) bool { return slices.Contains(app.Exceptions, Exception{Service: name, Kind: kind}) }
		if !pinned.MatchString(s.Image) {
			return refuse("image", "the image of %q has to look like registry/name:version@sha256:digest", name)
		}
		if s.Privileged && !excused("privileged") {
			return refuse("exception", "%q wants all rights, and app.yaml has no exception", name)
		}
		if s.NetworkMode != "" && (s.NetworkMode != "host" || !excused("host-network")) {
			return refuse("exception", "%q wants another network, and app.yaml has no exception", name)
		}
		for label := range s.Labels {
			if strings.HasPrefix(label, "com.docker.") {
				return refuse("label", "the label %q belongs to Docker", label)
			}
		}
		if s.ShmSize < 0 || s.ShmSize > maxSharedMemory {
			return refuse("memory", "%q wants more than %d bytes of shared memory", name, maxSharedMemory)
		}
		for _, folder := range s.Tmpfs {
			if err := checkTmpfs(folder); err != nil {
				return err
			}
		}
		for i := range s.Volumes {
			v := &s.Volumes[i]
			if v.Type != types.VolumeTypeBind || v.Bind == nil || path.Clean(v.Target) != v.Target || v.Target == "/" {
				return refuse("volume", "%q can't have a folder at %q", name, v.Target)
			}
			// Docker would quietly make a missing folder, also when a disk is missing.
			v.Bind.CreateHostPath = false
			if v.Source == dockerSocket {
				if !excused("docker-socket") {
					return refuse("exception", "%q wants the socket of Docker, and app.yaml has no exception", name)
				}
				continue
			}
			folder, own := strings.CutPrefix(v.Source, app.Folder+"/")
			if !own || !dataName.MatchString(folder) {
				return refuse("volume", "%q wants a folder that isn't its own", name)
			}
			if !slices.Contains(app.Data, folder) {
				return refuse("data", "app.yaml doesn't list the folder %q", folder)
			}
			used[folder] = true
		}
	}
	for _, folder := range app.Data {
		if !used[folder] {
			return refuse("data", "nothing uses the folder %q", folder)
		}
	}
	return nil
}

// checkTmpfs accepts "/path:size=64m" and harmless options. Without a size, it
// could take half of the server's memory.
func checkTmpfs(entry string) error {
	target, options, _ := strings.Cut(entry, ":")
	if !path.IsAbs(target) || path.Clean(target) != target || target == "/" {
		return refuse("memory", "%q isn't a path for tmpfs", target)
	}
	sizes := 0
	for option := range strings.SplitSeq(options, ",") {
		key, value, _ := strings.Cut(option, "=")
		switch key {
		case "rw", "ro", "noexec", "nosuid", "nodev", "mode":
		case "size":
			sizes++
			if n, ok := bytesOf(value); !ok || n > maxTmpfs {
				return refuse("memory", "tmpfs can have up to %d bytes", maxTmpfs)
			}
		default:
			return refuse("memory", "the option %q of tmpfs isn't allowed", option)
		}
	}
	if sizes != 1 {
		return refuse("memory", "tmpfs at %q needs one size, such as %s:size=64m", target, target)
	}
	return nil
}

func bytesOf(size string) (uint64, bool) {
	unit := 0
	if size != "" {
		unit = strings.IndexByte("kmg", size[len(size)-1]) + 1
	}
	if unit > 0 {
		size = size[:len(size)-1]
	}
	n, err := strconv.ParseUint(size, 10, 32) // so it can't overflow
	return n << (10 * unit), err == nil && n > 0
}
