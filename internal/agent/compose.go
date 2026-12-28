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

// Obsługa pliku docker-compose.yaml: wąski, ŚCISŁY podzbiór specyfikacji, tłumaczony na
// kontenery Quadlet. Zasada: dozwolone jest tylko to, co jawnie obsługujemy; wszystko inne
// kończy się błędem z wyjaśnieniem. Nic nie jest po cichu ignorowane poza kilkoma
// niegroźnymi polami (patrz ignoredKeys), o czym użytkownik dostaje ostrzeżenie.
//
// Co z izolacją? Rootless Podman uruchamia kontener jako UID klienta, więc kontener nie może
// niczego, czego nie mógłby klient na hoście (nie przeczyta /etc/shadow, nie zapisze w /etc).
// ALE pozwala na rzeczy, które łamią izolację między klientami, a nie uprawnienia roota:
// bind mount dowolnego katalogu czytelnego dla klienta, network_mode: host (dostęp do
// 127.0.0.1 hosta i usług innych klientów), pid: host (lista procesów innych klientów),
// urządzenia, gniazda D-Bus. Dlatego te opcje są tu zablokowane, a bind mounty możliwe tylko
// z katalogu projektu klienta.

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

// securityKeys: opcje zablokowane ze względów bezpieczeństwa (łamią izolację klientów).
var securityKeys = map[string]string{
	"privileged":          "pełne uprawnienia kontenera",
	"network_mode":        "współdzielenie sieci z hostem (dostęp do usług na 127.0.0.1 innych klientów)",
	"pid":                 "dostęp do procesów hosta",
	"ipc":                 "współdzielenie pamięci IPC z hostem",
	"uts":                 "współdzielenie przestrzeni nazw hosta",
	"userns_mode":         "zmiana mapowania użytkowników",
	"cgroup_parent":       "wybór cgroupy poza limitami konta",
	"cgroup":              "wybór trybu cgroup",
	"cap_add":             "dodatkowe uprawnienia (capabilities)",
	"devices":             "dostęp do urządzeń hosta",
	"device_cgroup_rules": "dostęp do urządzeń hosta",
	"security_opt":        "wyłączanie zabezpieczeń kontenera",
	"sysctls":             "zmiana parametrów jądra",
	"volumes_from":        "montowanie wolumenów innych kontenerów",
	"runtime":             "wybór środowiska uruchomieniowego",
}

// unsupportedKeys: bezpieczne, ale jeszcze nieobsługiwane.
var unsupportedKeys = map[string]string{
	"ports":       "publikowanie portów nie jest jeszcze dostępne (usuń sekcję; usługi w projekcie widzą się po nazwach)",
	"build":       "budowanie obrazów nie jest wspierane (użyj gotowego obrazu: image)",
	"env_file":    "użyj sekcji environment",
	"entrypoint":  "nadpisywanie entrypoint nie jest wspierane (użyj command)",
	"healthcheck": "healthcheck nie jest jeszcze wspierany",
	"deploy":      "sekcja deploy nie jest wspierana (limity ustawia administrator dla konta)",
	"networks":    "wszystkie usługi projektu dzielą jedną sieć; usuń sekcję networks",
	"links":       "usługi widzą się po nazwach w sieci projektu; usuń links",
	"tmpfs":       "tmpfs nie jest jeszcze wspierany",
	"secrets":     "secrets nie są wspierane",
	"configs":     "configs nie są wspierane",
	"extra_hosts": "extra_hosts nie jest wspierane",
	"dns":         "dns nie jest wspierane",
	"hostname":    "hostname nie jest wspierany (usługi widzą się po nazwie usługi)",
	"profiles":    "profiles nie są wspierane",
	"cap_drop":    "cap_drop nie jest wspierany",
	"read_only":   "read_only nie jest wspierane",
	"ulimits":     "ulimits nie są wspierane",
	"mem_limit":   "limity zasobów ustawia administrator dla konta",
	"cpus":        "limity zasobów ustawia administrator dla konta",
}

// ignoredKeys: niegroźne pola pomijane z ostrzeżeniem.
var ignoredKeys = map[string]string{
	"container_name": "nazwy kontenerów nadaje panel",
	"expose":         "porty nie są publikowane",
	"labels":         "etykiety nie są stosowane",
	"platform":       "platforma jest dobierana automatycznie",
	"pull_policy":    "obraz jest pobierany, gdy go brak",
}

type ComposeResult struct {
	Containers []Container
	Volumes    []string // pełne nazwy zadeklarowanych wolumenów podmana
	Warnings   []string
}

type problems struct{ list []string }

func (p *problems) add(f string, a ...any) {
	if len(p.list) < maxProblems {
		p.list = append(p.list, fmt.Sprintf(f, a...))
	} else if len(p.list) == maxProblems {
		p.list = append(p.list, "… (kolejne problemy pominięto)")
	}
}

func (p *problems) err() error {
	if len(p.list) == 0 {
		return nil
	}
	return invalidf("compose: znaleziono %d problemów:\n- %s", len(p.list), strings.Join(p.list, "\n- "))
}

func volumeFullName(project, vol string) string { return "podhost-" + project + "-" + vol }

// checkYAMLNode odrzuca konstrukcje, które pozwalają budować bomby (aliasy, kotwice, scalanie)
// oraz niestandardowe tagi, i ogranicza rozmiar drzewa.
func checkYAMLNode(n *yaml.Node, depth int, count *int) error {
	if *count++; *count > maxYAMLNodes {
		return invalidf("plik YAML jest zbyt rozbudowany (max %d węzłów)", maxYAMLNodes)
	}
	if depth > maxYAMLDepth {
		return invalidf("plik YAML jest zbyt zagnieżdżony (max %d poziomów)", maxYAMLDepth)
	}
	if n.Kind == yaml.AliasNode || n.Alias != nil {
		return invalidf("aliasy YAML (*nazwa) nie są wspierane")
	}
	if n.Anchor != "" {
		return invalidf("kotwice YAML (&nazwa) nie są wspierane")
	}
	switch n.Tag {
	case "", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!map", "!!seq", "!!timestamp":
	case "!!merge":
		return invalidf("klucze scalania YAML (<<) nie są wspierane")
	default:
		return invalidf("niestandardowy tag YAML %q nie jest wspierany", n.Tag)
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
		return nil, invalidf("plik compose jest pusty")
	}
	if len(data) > maxComposeBytes {
		return nil, invalidf("plik compose jest za duży (max %d KiB)", maxComposeBytes>>10)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, invalidf("plik compose musi być tekstem UTF-8")
	}
	defer func() { // biblioteka YAML nie powinna panikować, ale dane są niezaufane
		if r := recover(); r != nil {
			root, err = nil, invalidf("niepoprawny YAML")
		}
	}()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, invalidf("niepoprawny YAML: %v", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, invalidf("wiele dokumentów YAML (---) nie jest wspieranych")
	}
	count := 0
	if err := checkYAMLNode(&doc, 0, &count); err != nil {
		return nil, err
	}
	if err := doc.Decode(&root); err != nil {
		return nil, invalidf("niepoprawny YAML: %v", err)
	}
	if root == nil {
		return nil, invalidf("plik compose jest pusty")
	}
	return root, nil
}

// scalarString zamienia skalar YAML (napis, liczba, bool) na napis.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int, int64, uint64, float64, bool:
		return fmt.Sprint(x), true
	}
	return "", false
}

// expandDollar obsługuje zapis $$ (literalny $); interpolacja ${ZMIENNA} / $ZMIENNA nie jest wspierana.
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
			pr.add("%s: interpolacja zmiennych ($ZMIENNA, ${ZMIENNA}) nie jest wspierana; wpisz wartość wprost albo użyj $$ dla znaku $", where)
			return s
		default:
			b.WriteByte('$')
		}
	}
	return b.String()
}

func asMap(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok }

// ParseCompose tłumaczy plik compose na kontenery projektu. Zbiera wszystkie problemy naraz.
func ParseCompose(project string, data []byte) (*ComposeResult, error) {
	if !projectNameRe.MatchString(project) {
		return nil, invalidf("nazwa projektu %q: dozwolone [a-z][a-z0-9-], 2-12 znaków", project)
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
			warn("pole version jest przestarzałe i ignorowane")
		case k == "name":
			warn("pole name jest ignorowane (nazwa projektu pochodzi z panelu)")
		case strings.HasPrefix(k, "x-"):
		case k == "networks" || k == "secrets" || k == "configs":
			pr.add("%s: sekcja najwyższego poziomu nie jest wspierana", k)
		default:
			pr.add("%s: nieznany klucz najwyższego poziomu", k)
		}
	}

	declared := map[string]bool{}
	if v := root["volumes"]; v != nil {
		vm, ok := asMap(v)
		if !ok {
			pr.add("volumes: oczekiwano mapy nazwanych wolumenów")
		}
		for _, name := range sortedKeys(vm) {
			if !volumeKeyRe.MatchString(name) {
				pr.add("volumes.%s: niedozwolona nazwa wolumenu", name)
				continue
			}
			if def, isNil := vm[name], vm[name] == nil; !isNil {
				if dm, ok := asMap(def); !ok || len(dm) != 0 {
					pr.add("volumes.%s: opcje wolumenu (driver, driver_opts, external, name...) są zablokowane, bo driver_opts pozwala zamontować katalogi hosta", name)
					continue
				}
			}
			declared[name] = true
			res.Volumes = append(res.Volumes, volumeFullName(project, name))
		}
	}

	svcs, ok := asMap(root["services"])
	switch {
	case !ok || len(svcs) == 0:
		pr.add("services: wymagana jest niepusta mapa usług")
	case len(svcs) > maxProjectServices:
		pr.add("services: za dużo usług (%d, max %d)", len(svcs), maxProjectServices)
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

	// zależności: istnienie, brak pętli
	for _, sname := range sortedKeys(deps) {
		for _, d := range deps[sname] {
			if _, ok := svcs[d]; !ok {
				pr.add("services.%s.depends_on: nieznana usługa %q", sname, d)
			}
		}
	}
	if cyc := findCycle(deps); cyc != "" {
		pr.add("depends_on: cykl zależności (%s)", cyc)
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

func parseService(project, sname string, raw any, declared map[string]bool, pr *problems) (*Container, []string, []string) {
	where := "services." + sname
	var warns []string
	if !serviceNameRe.MatchString(sname) {
		pr.add("%s: nazwa usługi: dozwolone [a-z][a-z0-9-], 1-18 znaków", where)
		return nil, nil, nil
	}
	svc, ok := asMap(raw)
	if !ok {
		pr.add("%s: oczekiwano mapy opcji usługi", where)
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
				pr.add("%s: oczekiwano napisu", w)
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
				pr.add("%s: dozwolone no, always, unless-stopped, on-failure", w)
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
				pr.add("%s: oczekiwano uid[:gid] lub nazwa[:grupa]", w)
				break
			}
			c.User = s
		case k == "tty" || k == "stdin_open":
			b, ok := v.(bool)
			if !ok {
				pr.add("%s: oczekiwano true lub false", w)
			}
			if b {
				c.Interactive = true
			}
		case strings.HasPrefix(k, "x-"):
		default:
			if why, ok := securityKeys[k]; ok {
				pr.add("%s: zablokowane ze względów bezpieczeństwa (%s)", w, why)
			} else if why, ok := unsupportedKeys[k]; ok {
				pr.add("%s: %s", w, why)
			} else if why, ok := ignoredKeys[k]; ok {
				warns = append(warns, fmt.Sprintf("%s: pominięto (%s)", w, why))
			} else {
				pr.add("%s: nieznany lub nieobsługiwany klucz", w)
			}
		}
	}
	if c.Image == "" && svc["image"] == nil {
		pr.add("%s: brak pola image", where)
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
				pr.add("%s[%d]: oczekiwano napisu", w, i)
				return nil
			}
			args = append(args, expandDollar(s, fmt.Sprintf("%s[%d]", w, i), pr))
		}
	default:
		pr.add("%s: oczekiwano napisu lub listy", w)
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
			pr.add("%s.%s: zmienna bez wartości (dziedziczenie z hosta) nie jest wspierana", w, k)
			return
		}
		s, ok := scalarString(val)
		if !ok {
			pr.add("%s.%s: oczekiwano napisu, liczby lub true/false", w, k)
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
				pr.add("%s[%d]: oczekiwano NAZWA=wartość", w, i)
				continue
			}
			k, val, has := strings.Cut(s, "=")
			set(k, val, has)
		}
	default:
		pr.add("%s: oczekiwano mapy lub listy NAZWA=wartość", w)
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

func parseComposeMounts(project string, v any, w string, declared map[string]bool, pr *problems) []Mount {
	list, ok := v.([]any)
	if !ok {
		pr.add("%s: oczekiwano listy", w)
		return nil
	}
	var out []Mount
	targets := map[string]bool{}
	for i, e := range list {
		wi := fmt.Sprintf("%s[%d]", w, i)
		spec, ok := e.(string)
		if !ok {
			pr.add("%s: składnia rozszerzona (type/source/target) nie jest wspierana; użyj zapisu ŹRÓDŁO:CEL[:ro]", wi)
			continue
		}
		spec = expandDollar(spec, wi, pr)
		parts := strings.Split(spec, ":")
		if len(parts) < 2 || len(parts) > 3 {
			pr.add("%s: %q: oczekiwano ŹRÓDŁO:CEL[:opcje] (wolumeny anonimowe nie są wspierane)", wi, spec)
			continue
		}
		src, target := parts[0], parts[1]
		m := Mount{Target: target}
		switch {
		case src == "":
			pr.add("%s: puste źródło", wi)
			continue
		case strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~"):
			pr.add("%s: ścieżka hosta %q jest zablokowana ze względów bezpieczeństwa; bind mount możliwy tylko z katalogu projektu (np. ./dane:%s)", wi, src, target)
			continue
		case src == "." || src == ".." || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../"):
			clean := path.Clean(src)
			if clean == ".." || strings.HasPrefix(clean, "../") {
				pr.add("%s: %q wychodzi poza katalog projektu", wi, src)
				continue
			}
			if !bindSrcRe.MatchString(clean) {
				pr.add("%s: ścieżka %q: dozwolone litery, cyfry i znaki . _ - /", wi, src)
				continue
			}
			m.Kind, m.Source = "bind", clean
		default:
			if !declared[src] {
				pr.add("%s: wolumen %q nie jest zadeklarowany w sekcji volumes (ścieżki względne zapisuj jako ./katalog)", wi, src)
				continue
			}
			m.Kind, m.Source = "volume", volumeFullName(project, src)
		}
		if err := validateDataPath(target); err != nil {
			pr.add("%s: cel: %v", wi, err)
			continue
		}
		if targets[target] {
			pr.add("%s: cel %s jest zamontowany więcej niż raz", wi, target)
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
				return "", invalidf("opcje z i Z wykluczają się")
			}
			relabel = o
		default:
			return "", invalidf("opcja wolumenu %q nie jest wspierana (dozwolone: ro, rw, z, Z)", o)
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
				pr.add("%s[%d]: oczekiwano nazwy usługi", w, i)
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
					pr.add("%s.%s: tylko condition: service_started jest wspierane", w, name)
				}
			} else if x[name] != nil {
				pr.add("%s.%s: oczekiwano mapy z condition", w, name)
			}
			out = append(out, name)
		}
	default:
		pr.add("%s: oczekiwano listy lub mapy", w)
	}
	return out
}
