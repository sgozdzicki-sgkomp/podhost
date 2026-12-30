package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	yaml "github.com/sgozdzicki-sgkomp/podhost/internal/yamlv3"
)

// Compose file support: a narrow, strict subset of the specification translated into
// Quadlet containers. Only explicitly supported features are allowed; everything else
// returns a descriptive error. A few harmless fields (see ignoredKeys) are ignored with a warning.
//
// Rootless Podman runs containers as the customer's UID, so a container cannot do anything
// the customer could not do on the host (for example, it cannot read /etc/shadow or write to /etc).
// However, some options can break isolation between customers without granting root access:
// arbitrary readable host bind mounts, network_mode: host (access to host loopback and other
// customers' services), pid: host (visibility into other customers' processes), devices, and D-Bus
// sockets. These options are blocked; bind mounts are restricted to the customer's project directory.

const (
	maxComposeBytes    = 128 << 10
	maxYAMLNodes       = 5000
	maxYAMLDepth       = 16
	maxProjectServices = 10
	maxProblems        = 30
)

var (
	projectNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,11}$`)
	serviceNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,17}$`)
	volumeKeyRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,40}$`)
	composeUserRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,31})?$`)
	bindSrcRe     = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	restartRe     = regexp.MustCompile(`^(no|always|unless-stopped|on-failure(:[0-9]+)?)$`)
	nameCharRe    = regexp.MustCompile(`[A-Za-z_]`)
)

// securityKeys lists options blocked because they break customer isolation.
var securityKeys = map[string]string{
	"privileged":          "privileged container access",
	"network_mode":        "sharing the host network (including access to other customers' services on 127.0.0.1)",
	"pid":                 "access to host processes",
	"ipc":                 "sharing the host IPC namespace",
	"uts":                 "sharing the host UTS namespace",
	"userns_mode":         "changing user namespace mappings",
	"cgroup_parent":       "selecting a cgroup outside the account's limits",
	"cgroup":              "selecting the cgroup mode",
	"cap_add":             "adding capabilities",
	"devices":             "access to host devices",
	"device_cgroup_rules": "access to host devices",
	"security_opt":        "disabling container security features",
	"sysctls":             "changing kernel parameters",
	"volumes_from":        "mounting volumes from other containers",
	"runtime":             "selecting a runtime",
}

// unsupportedKeys lists safe features that are not supported yet.
var unsupportedKeys = map[string]string{
	"ports":       "Compose port publishing is not supported; enable public HTTP access from the service container page instead",
	"build":       "building images is not supported (use a prebuilt image with image)",
	"env_file":    "use the environment section instead",
	"entrypoint":  "overriding entrypoint is not supported (use command instead)",
	"healthcheck": "healthcheck is not supported yet",
	"deploy":      "the deploy section is not supported (an administrator sets account limits)",
	"networks":    "all project services share one network; remove the networks section",
	"links":       "services can reach each other by name on the project network; remove links",
	"tmpfs":       "tmpfs is not supported yet",
	"secrets":     "secrets are not supported",
	"configs":     "configs are not supported",
	"extra_hosts": "extra_hosts is not supported",
	"dns":         "dns is not supported",
	"hostname":    "hostname is not supported (services are reachable by service name)",
	"profiles":    "profiles are not supported",
	"cap_drop":    "cap_drop is not supported",
	"read_only":   "read_only is not supported",
	"ulimits":     "ulimits are not supported",
	"mem_limit":   "an administrator sets account resource limits",
	"cpus":        "an administrator sets account resource limits",
}

// ignoredKeys lists harmless fields that are ignored with a warning.
var ignoredKeys = map[string]string{
	"container_name": "container names are assigned by the panel",
	"expose":         "ports are not published automatically; enable public HTTP access from the service container page instead",
	"labels":         "labels are not applied",
	"platform":       "the platform is selected automatically",
	"pull_policy":    "the image is pulled when it is missing",
}

type ComposeResult struct {
	Containers []Container
	Volumes    []string // Full names of declared Podman volumes.
	Warnings   []string
}

type composeVolume struct {
	podmanName   string
	sharedVolume string
}

type problems struct{ list []string }

func (p *problems) add(f string, a ...any) {
	if len(p.list) < maxProblems {
		p.list = append(p.list, fmt.Sprintf(f, a...))
	} else if len(p.list) == maxProblems {
		p.list = append(p.list, "… (additional problems omitted)")
	}
}

func (p *problems) err() error {
	if len(p.list) == 0 {
		return nil
	}
	return invalidf("compose: found %d problem(s):\n- %s", len(p.list), strings.Join(p.list, "\n- "))
}

func volumeFullName(project, vol string) string { return "podhost-" + project + "-" + vol }

// checkYAMLNode rejects YAML features that can create expansion bombs (aliases, anchors, merges)
// and custom tags, and limits the size of the syntax tree.
func checkYAMLNode(n *yaml.Node, depth int, count *int) error {
	if *count++; *count > maxYAMLNodes {
		return invalidf("YAML file is too complex (maximum %d nodes)", maxYAMLNodes)
	}
	if depth > maxYAMLDepth {
		return invalidf("YAML file is nested too deeply (maximum %d levels)", maxYAMLDepth)
	}
	if n.Kind == yaml.AliasNode || n.Alias != nil {
		return invalidf("YAML aliases (*name) are not supported")
	}
	if n.Anchor != "" {
		return invalidf("YAML anchors (&name) are not supported")
	}
	switch n.Tag {
	case "", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!map", "!!seq", "!!timestamp":
	case "!!merge":
		return invalidf("YAML merge keys (<<) are not supported")
	default:
		return invalidf("custom YAML tag %q is not supported", n.Tag)
	}
	for _, c := range n.Content {
		if err := checkYAMLNode(c, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

func parseYAMLDocument(data []byte) (root map[string]any, err error) {
	if len(data) == 0 || len(bytes.TrimSpace(data)) == 0 {
		return nil, invalidf("Compose file is empty")
	}
	if len(data) > maxComposeBytes {
		return nil, invalidf("Compose file is too large (maximum %d KiB)", maxComposeBytes>>10)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, invalidf("Compose file must be UTF-8 text")
	}
	defer func() { // The YAML library should not panic, but the input is untrusted.
		if r := recover(); r != nil {
			root, err = nil, invalidf("invalid YAML")
		}
	}()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, invalidf("invalid YAML: %v", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, invalidf("multiple YAML documents (---) are not supported")
	}
	count := 0
	if err := checkYAMLNode(&doc, 0, &count); err != nil {
		return nil, err
	}
	if err := doc.Decode(&root); err != nil {
		return nil, invalidf("invalid YAML: %v", err)
	}
	if root == nil {
		return nil, invalidf("Compose file is empty")
	}
	return root, nil
}

// scalarString converts a YAML scalar (string, number, or boolean) to a string.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int, int64, uint64, float64, bool:
		return fmt.Sprint(x), true
	}
	return "", false
}

// expandDollar supports $$ as a literal dollar sign; ${VARIABLE} and $VARIABLE interpolation are unsupported.
func expandDollar(s, where string, pr *problems) string {
	if !strings.Contains(s, "$") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			b.WriteByte(s[i])
			continue
		}
		switch {
		case i+1 < len(s) && s[i+1] == '$':
			b.WriteByte('$')
			i++
		case i+1 < len(s) && (s[i+1] == '{' || nameCharRe.Match([]byte{s[i+1]})):
			pr.add("%s: variable interpolation ($VARIABLE, ${VARIABLE}) is not supported; provide a literal value or use $$ for a dollar sign", where)
			return s
		default:
			b.WriteByte('$')
		}
	}
	return b.String()
}

func asMap(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok }

// ParseCompose converts a Compose file into project containers and collects all validation problems.
func ParseCompose(project string, data []byte) (*ComposeResult, error) {
	if !projectNameRe.MatchString(project) {
		return nil, invalidf("project name %q: must match [a-z][a-z0-9-] and be 2–12 characters long", project)
	}
	root, err := parseYAMLDocument(data)
	if err != nil {
		return nil, err
	}
	pr := &problems{}
	res := &ComposeResult{}
	warn := func(f string, a ...any) { res.Warnings = append(res.Warnings, fmt.Sprintf(f, a...)) }

	for _, k := range sortedKeys(root) {
		switch {
		case k == "services" || k == "volumes":
		case k == "version":
			warn("the version field is obsolete and ignored")
		case k == "name":
			warn("the name field is ignored (the project name comes from the panel)")
		case strings.HasPrefix(k, "x-"):
		case k == "networks" || k == "secrets" || k == "configs":
			pr.add("%s: top-level section is not supported", k)
		default:
			pr.add("%s: unknown top-level key", k)
		}
	}

	declared := map[string]composeVolume{}
	if v := root["volumes"]; v != nil {
		vm, ok := asMap(v)
		if !ok {
			pr.add("volumes: expected a map of named volumes")
		}
		for _, name := range sortedKeys(vm) {
			if !volumeKeyRe.MatchString(name) {
				pr.add("volumes.%s: invalid volume name", name)
				continue
			}
			if def := vm[name]; def != nil {
				dm, ok := asMap(def)
				if !ok {
					pr.add("volumes.%s: volume options are not supported", name)
					continue
				}
				if external, exists := dm["external"]; exists {
					isExternal, ok := external.(bool)
					if !ok || !isExternal || len(dm) != 1 {
						pr.add("volumes.%s: only external: true is supported for shared account storage", name)
						continue
					}
					declared[name] = composeVolume{
						podmanName: sharedVolumePodmanName(name), sharedVolume: name,
					}
					continue
				}
				if len(dm) != 0 {
					pr.add("volumes.%s: volume options (driver, driver_opts, name, etc.) are blocked because driver_opts can mount host directories", name)
					continue
				}
			}
			declared[name] = composeVolume{podmanName: volumeFullName(project, name)}
			res.Volumes = append(res.Volumes, volumeFullName(project, name))
		}
	}

	svcs, ok := asMap(root["services"])
	switch {
	case !ok || len(svcs) == 0:
		pr.add("services: a non-empty service map is required")
	case len(svcs) > maxProjectServices:
		pr.add("services: too many services (%d; maximum %d)", len(svcs), maxProjectServices)
	}

	deps := map[string][]string{}
	for _, sname := range sortedKeys(svcs) {
		c, d, w := parseService(project, sname, svcs[sname], declared, pr)
		res.Warnings = append(res.Warnings, w...)
		if c != nil {
			res.Containers = append(res.Containers, *c)
			deps[sname] = d
		}
	}

	// Check that dependencies exist and do not form cycles.
	for _, sname := range sortedKeys(deps) {
		for _, d := range deps[sname] {
			if _, ok := svcs[d]; !ok {
				pr.add("services.%s.depends_on: unknown service %q", sname, d)
			}
		}
	}
	if cyc := findCycle(deps); cyc != "" {
		pr.add("depends_on: dependency cycle (%s)", cyc)
	}
	for i := range res.Containers {
		c := &res.Containers[i]
		for _, d := range deps[c.Service] {
			c.DependsOn = append(c.DependsOn, project+"-"+d)
		}
	}
	if err := pr.err(); err != nil {
		return nil, err
	}
	return res, nil
}

func findCycle(deps map[string][]string) string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var stack []string
	var visit func(string) string
	visit = func(n string) string {
		color[n] = grey
		stack = append(stack, n)
		for _, d := range deps[n] {
			switch color[d] {
			case grey:
				return strings.Join(append(append([]string{}, stack...), d), " -> ")
			case white:
				if _, known := deps[d]; known {
					if c := visit(d); c != "" {
						return c
					}
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return ""
	}
	for _, n := range sortedKeys(deps) {
		if color[n] == white {
			if c := visit(n); c != "" {
				return c
			}
		}
	}
	return ""
}

func parseService(project, sname string, raw any, declared map[string]composeVolume, pr *problems) (*Container, []string, []string) {
	where := "services." + sname
	var warns []string
	if !serviceNameRe.MatchString(sname) {
		pr.add("%s: service name must match [a-z][a-z0-9-] and be 1–18 characters long", where)
		return nil, nil, nil
	}
	svc, ok := asMap(raw)
	if !ok {
		pr.add("%s: expected a map of service options", where)
		return nil, nil, nil
	}
	c := &Container{Name: project + "-" + sname, Project: project, Service: sname}
	if err := validateContainerName(c.Name); err != nil {
		pr.add("%s: %v", where, err)
	}
	var depends []string

	for _, k := range sortedKeys(svc) {
		v := svc[k]
		w := where + "." + k
		switch {
		case k == "image":
			s, ok := scalarString(v)
			if !ok {
				pr.add("%s: expected a string", w)
				break
			}
			img, err := normalizeImage(expandDollar(s, w, pr))
			if err != nil {
				pr.add("%s: %v", w, err)
			}
			c.Image = img
		case k == "command":
			c.Command = parseComposeCommand(v, w, pr)
		case k == "environment":
			c.Env = parseComposeEnv(v, w, pr)
		case k == "volumes":
			c.Mounts = parseComposeMounts(project, v, w, declared, pr)
		case k == "depends_on":
			depends = parseDependsOn(v, w, pr)
		case k == "restart":
			s, _ := scalarString(v)
			if !restartRe.MatchString(s) {
				pr.add("%s: allowed values are no, always, unless-stopped, on-failure", w)
				break
			}
			switch {
			case s == "no":
				c.Restart = "no"
			case strings.HasPrefix(s, "on-failure"):
				c.Restart = "on-failure"
			default:
				c.Restart = "always"
			}
		case k == "working_dir":
			s, _ := scalarString(v)
			if err := validateDataPath(s); err != nil {
				pr.add("%s: %v", w, err)
				break
			}
			c.WorkDir = s
		case k == "user":
			s, _ := scalarString(v)
			if !composeUserRe.MatchString(s) {
				pr.add("%s: expected uid[:gid] or name[:group]", w)
				break
			}
			c.User = s
		case k == "tty" || k == "stdin_open":
			b, ok := v.(bool)
			if !ok {
				pr.add("%s: expected true or false", w)
			}
			if b {
				c.Interactive = true
			}
		case strings.HasPrefix(k, "x-"):
		default:
			if why, ok := securityKeys[k]; ok {
				pr.add("%s: blocked for security reasons (%s)", w, why)
			} else if why, ok := unsupportedKeys[k]; ok {
				pr.add("%s: %s", w, why)
			} else if why, ok := ignoredKeys[k]; ok {
				warns = append(warns, fmt.Sprintf("%s: ignored (%s)", w, why))
			} else {
				pr.add("%s: unknown or unsupported key", w)
			}
		}
	}
	if c.Image == "" && svc["image"] == nil {
		pr.add("%s: missing image field", where)
	}
	return c, depends, warns
}

func parseComposeCommand(v any, w string, pr *problems) []string {
	var args []string
	switch x := v.(type) {
	case string:
		var err error
		if args, err = SplitCommand(expandDollar(x, w, pr)); err != nil {
			pr.add("%s: %v", w, err)
			return nil
		}
	case []any:
		for i, e := range x {
			s, ok := scalarString(e)
			if !ok {
				pr.add("%s[%d]: expected a string", w, i)
				return nil
			}
			args = append(args, expandDollar(s, fmt.Sprintf("%s[%d]", w, i), pr))
		}
	default:
		pr.add("%s: expected a string or list", w)
		return nil
	}
	if err := validateCommand(args); err != nil {
		pr.add("%s: %v", w, err)
	}
	return args
}

func parseComposeEnv(v any, w string, pr *problems) map[string]string {
	env := map[string]string{}
	set := func(k string, val any, hasVal bool) {
		if !hasVal || val == nil {
			pr.add("%s.%s: variables without values (inheriting from the host) are not supported", w, k)
			return
		}
		s, ok := scalarString(val)
		if !ok {
			pr.add("%s.%s: expected a string, number, or boolean", w, k)
			return
		}
		env[k] = expandDollar(s, w+"."+k, pr)
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			set(k, x[k], true)
		}
	case []any:
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				pr.add("%s[%d]: expected NAME=value", w, i)
				continue
			}
			k, val, has := strings.Cut(s, "=")
			set(k, val, has)
		}
	default:
		pr.add("%s: expected a map or list of NAME=value entries", w)
		return nil
	}
	if err := validateEnv(env); err != nil {
		pr.add("%s: %v", w, err)
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

func parseComposeMounts(project string, v any, w string, declared map[string]composeVolume, pr *problems) []Mount {
	list, ok := v.([]any)
	if !ok {
		pr.add("%s: expected a list", w)
		return nil
	}
	var out []Mount
	targets := map[string]bool{}
	for i, e := range list {
		wi := fmt.Sprintf("%s[%d]", w, i)
		spec, ok := e.(string)
		if !ok {
			pr.add("%s: long syntax (type/source/target) is not supported; use SOURCE:TARGET[:ro]", wi)
			continue
		}
		spec = expandDollar(spec, wi, pr)
		parts := strings.Split(spec, ":")
		if len(parts) < 2 || len(parts) > 3 {
			pr.add("%s: %q: expected SOURCE:TARGET[:options] (anonymous volumes are not supported)", wi, spec)
			continue
		}
		src, target := parts[0], parts[1]
		m := Mount{Target: target}
		switch {
		case src == "":
			pr.add("%s: source cannot be empty", wi)
			continue
		case strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~"):
			pr.add("%s: host path %q is blocked for security reasons; bind mounts are allowed only from the project directory (e.g. ./data:%s)", wi, src, target)
			continue
		case src == "." || src == ".." || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../"):
			clean := path.Clean(src)
			if clean == ".." || strings.HasPrefix(clean, "../") {
				pr.add("%s: %q resolves outside the project directory", wi, src)
				continue
			}
			if !bindSrcRe.MatchString(clean) {
				pr.add("%s: path %q: only letters, digits, and . _ - / are allowed", wi, src)
				continue
			}
			m.Kind, m.Source = "bind", clean
		default:
			volume, ok := declared[src]
			if !ok {
				pr.add("%s: volume %q is not declared in the volumes section (write relative paths as ./directory)", wi, src)
				continue
			}
			m.Kind, m.Source, m.SharedVolume = "volume", volume.podmanName, volume.sharedVolume
		}
		if err := validateDataPath(target); err != nil {
			pr.add("%s: cel: %v", wi, err)
			continue
		}
		if targets[target] {
			pr.add("%s: target %s is mounted more than once", wi, target)
			continue
		}
		targets[target] = true
		if len(parts) == 3 {
			opts, err := parseMountOptions(parts[2])
			if err != nil {
				pr.add("%s: %v", wi, err)
				continue
			}
			m.Options = opts
		}
		out = append(out, m)
	}
	return out
}

func parseMountOptions(s string) (string, error) {
	var ro, relabel string
	for _, o := range strings.Split(s, ",") {
		switch o {
		case "ro":
			ro = "ro"
		case "rw":
		case "z", "Z":
			if relabel != "" && relabel != o {
				return "", invalidf("volume options z and Z are mutually exclusive")
			}
			relabel = o
		default:
			return "", invalidf("volume option %q is not supported (allowed: ro, rw, z, Z)", o)
		}
	}
	var parts []string
	for _, p := range []string{ro, relabel} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ","), nil
}

func parseDependsOn(v any, w string, pr *problems) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				pr.add("%s[%d]: expected a service name", w, i)
				continue
			}
			out = append(out, s)
		}
	case map[string]any:
		for _, name := range sortedKeys(x) {
			if cond, ok := asMap(x[name]); ok {
				for ck, cv := range cond {
					if ck == "condition" && cv == "service_started" {
						continue
					}
					pr.add("%s.%s: only condition: service_started is supported", w, name)
				}
			} else if x[name] != nil {
				pr.add("%s.%s: expected a map with condition", w, name)
			}
			out = append(out, name)
		}
	default:
		pr.add("%s: expected a list or map", w)
	}
	return out
}
