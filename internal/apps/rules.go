package apps

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const (
	appData      = "APP_DATA"
	dockerSocket = "/var/run/docker.sock"

	maxSharedMemory = 512 << 20
	maxTmpfs        = 256 << 20
	maxMemory       = 1 << 30 // both kinds, in the whole app

	maxStop   = 10 * time.Minute
	maxHealth = time.Hour
)

var (
	dataName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	mount    = regexp.MustCompile(`^\$\{APP_DATA\}/[A-Za-z0-9_-]+:/[^:$]*(?::ro)?$`)
	variable = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}`)
	pinned   = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(:\d+)?/[a-z0-9._/-]+:\w[\w.-]*@sha256:[0-9a-f]{64}$`)
)

// checkText looks at the file as the author wrote it.
func checkText(doc *yaml.Node, app App) error {
	services, needs, variables := 0, 0, 0
	return walk(doc, "", fromCatalogue, func(at string, n *yaml.Node) error {
		switch at {
		case "services.*":
			services++
		case "services.*.depends_on":
			if n.Kind == yaml.SequenceNode {
				needs += len(n.Content)
			}
		case "services.*.depends_on.*":
			needs++
		case "services.*.environment.*":
			variables++
		}
		if services > maxServices || needs > maxNeeds || variables > maxVariables {
			return refuse("limit", "an app can have %d services, %d entries of depends_on and %d variables", maxServices, maxNeeds, maxVariables)
		}
		switch at {
		case "services.*.volumes":
			if n.Kind == yaml.ScalarNode && strings.HasPrefix(n.Value, dockerSocket) {
				return refuse("exception", "no app may use the socket of Docker, in line %d", n.Line)
			}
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
	var memory uint64
	for name, s := range p.Services {
		if !pinned.MatchString(s.Image) {
			return refuse("image", "the image of %q has to look like registry/name:version@sha256:digest", name)
		}
		// Also with an exception in app.yaml: the owner hasn't decided whether an app
		// may have one. See docs/design/2026-12-25-app-safety-check.md.
		if s.Privileged {
			return refuse("exception", "%q wants all rights, and no app may have them", name)
		}
		if s.NetworkMode != "" {
			return refuse("exception", "%q wants another network, and no app may have one", name)
		}
		if err := checkTimes(name, s); err != nil {
			return err
		}
		for label := range s.Labels {
			if strings.HasPrefix(label, "com.docker.") {
				return refuse("label", "the label %q belongs to Docker", label)
			}
		}
		if s.ShmSize < 0 || s.ShmSize > maxSharedMemory {
			return refuse("memory", "%q wants more than %d bytes of shared memory", name, maxSharedMemory)
		}
		memory += uint64(s.ShmSize)
		for _, folder := range s.Tmpfs {
			size, err := checkTmpfs(folder)
			if err != nil {
				return err
			}
			memory += size
		}
		if memory > maxMemory {
			return refuse("memory", "the app wants more than %d bytes for tmpfs and shared memory", maxMemory)
		}
		for i := range s.Volumes {
			v := &s.Volumes[i]
			if v.Type != types.VolumeTypeBind || v.Bind == nil || !harmless(v.Target) {
				return refuse("volume", "%q can't have a folder at %q", name, v.Target)
			}
			// Docker would quietly make a missing folder, also when a disk is missing.
			v.Bind.CreateHostPath = false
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

// harmless refuses a place in the container over which nothing may lie: all of it,
// and the folders where the kernel shows itself. Containers have escaped that way.
func harmless(target string) bool {
	if !path.IsAbs(target) || path.Clean(target) != target {
		return false
	}
	top, _, _ := strings.Cut(target[1:], "/")
	return !slices.Contains([]string{"", "proc", "sys", "dev"}, top)
}

// checkTimes keeps an app from holding up every stop and update, and from checking
// itself without a pause.
func checkTimes(name string, s types.ServiceConfig) error {
	between := func(d *types.Duration, most time.Duration) bool {
		return d == nil || time.Duration(*d) >= time.Second && time.Duration(*d) <= most
	}
	if !between(s.StopGracePeriod, maxStop) {
		return refuse("time", "%q can take between 1 second and %s to stop", name, maxStop)
	}
	if h := s.HealthCheck; h != nil {
		for _, d := range []*types.Duration{h.Interval, h.Timeout, h.StartPeriod} {
			if !between(d, maxHealth) {
				return refuse("time", "the times of the health check of %q have to be between 1 second and %s", name, maxHealth)
			}
		}
	}
	return nil
}

// checkTmpfs accepts "/path:size=64m" and harmless options. Without a size, it
// could take half of the server's memory. It returns the size.
func checkTmpfs(entry string) (uint64, error) {
	target, options, _ := strings.Cut(entry, ":")
	if !harmless(target) {
		return 0, refuse("memory", "%q isn't a path for tmpfs", target)
	}
	sizes, total := 0, uint64(0)
	for option := range strings.SplitSeq(options, ",") {
		key, value, _ := strings.Cut(option, "=")
		switch key {
		case "rw", "ro", "noexec", "nosuid", "nodev", "mode":
		case "size":
			sizes++
			n, ok := bytesOf(value)
			if !ok || n > maxTmpfs {
				return 0, refuse("memory", "tmpfs can have up to %d bytes", maxTmpfs)
			}
			total = n
		default:
			return 0, refuse("memory", "the option %q of tmpfs isn't allowed", option)
		}
	}
	if sizes != 1 {
		return 0, refuse("memory", "tmpfs at %q needs one size, such as %s:size=64m", target, target)
	}
	return total, nil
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
