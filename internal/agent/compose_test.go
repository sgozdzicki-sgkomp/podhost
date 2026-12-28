package agent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const wordpressCompose = `
services:
  db:
    image: mariadb:11
    restart: always
    environment:
      MARIADB_DATABASE: wp
      MARIADB_USER: wp
      MARIADB_PASSWORD: 'p@ss "w0rd" $$HOME #!'
      MARIADB_ROOT_PASSWORD: rootsecret
    volumes:
      - db_data:/var/lib/mysql
  wordpress:
    image: wordpress:latest
    restart: unless-stopped
    depends_on: [db]
    environment:
      - WORDPRESS_DB_HOST=db
      - WORDPRESS_DB_USER=wp
    volumes:
      - wp_data:/var/www/html
      - ./themes:/var/www/html/wp-content/themes:ro
  debian:
    image: debian:trixie
    tty: true
    stdin_open: true
    command: sleep infinity
volumes:
  db_data:
  wp_data: {}
`

func TestParseComposeWordPress(t *testing.T) {
	res, err := ParseCompose("wp", []byte(wordpressCompose))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Container{}
	for _, c := range res.Containers {
		by[c.Service] = c
	}
	if len(by) != 3 || by["db"].Name != "wp-db" || by["wordpress"].Name != "wp-wordpress" {
		t.Fatalf("%+v", res.Containers)
	}
	db, wp, deb := by["db"], by["wordpress"], by["debian"]
	if db.Image != "docker.io/library/mariadb:11" || db.Restart != "always" || db.Project != "wp" {
		t.Errorf("db: %+v", db)
	}
	if db.Env["MARIADB_PASSWORD"] != `p@ss "w0rd" $HOME #!` {
		t.Errorf("$$ powinno dać $, a znaki specjalne zostać: %q", db.Env["MARIADB_PASSWORD"])
	}
	if !reflect.DeepEqual(db.Mounts, []Mount{{Kind: "volume", Source: "podhost-wp-db_data", Target: "/var/lib/mysql"}}) {
		t.Errorf("db mounts: %+v", db.Mounts)
	}
	if wp.Restart != "always" || !reflect.DeepEqual(wp.DependsOn, []string{"wp-db"}) || wp.Env["WORDPRESS_DB_HOST"] != "db" {
		t.Errorf("wordpress: %+v", wp)
	}
	wantMounts := []Mount{
		{Kind: "volume", Source: "podhost-wp-wp_data", Target: "/var/www/html"},
		{Kind: "bind", Source: "themes", Target: "/var/www/html/wp-content/themes", Options: "ro"},
	}
	if !reflect.DeepEqual(wp.Mounts, wantMounts) {
		t.Errorf("wordpress mounts: %+v", wp.Mounts)
	}
	if !deb.Interactive || !reflect.DeepEqual(deb.Command, []string{"sleep", "infinity"}) {
		t.Errorf("debian: %+v", deb)
	}
	if !reflect.DeepEqual(res.Volumes, []string{"podhost-wp-db_data", "podhost-wp-wp_data"}) {
		t.Errorf("volumes: %v", res.Volumes)
	}
}

func TestParseComposeRejectsDangerousOptions(t *testing.T) {
	svc := func(body string) string { return "services:\n  app:\n    image: debian\n" + body }
	cases := []struct{ name, yaml, want string }{
		{"privileged", svc("    privileged: true\n"), "privileged"},
		{"network host", svc("    network_mode: host\n"), "network_mode"},
		{"pid host", svc("    pid: host\n"), "pid"},
		{"ipc host", svc("    ipc: host\n"), "ipc"},
		{"userns", svc("    userns_mode: host\n"), "userns_mode"},
		{"cap_add", svc("    cap_add: [SYS_ADMIN]\n"), "cap_add"},
		{"devices", svc("    devices: ['/dev/sda:/dev/sda']\n"), "devices"},
		{"security_opt", svc("    security_opt: ['seccomp=unconfined']\n"), "security_opt"},
		{"sysctls", svc("    sysctls: {net.ipv4.ip_forward: 1}\n"), "sysctls"},
		{"volumes_from", svc("    volumes_from: [other]\n"), "volumes_from"},
		{"cgroup_parent", svc("    cgroup_parent: /system.slice\n"), "cgroup_parent"},
		{"bind /etc", svc("    volumes: ['/etc:/host-etc']\n"), "zablokowana"},
		{"bind /", svc("    volumes: ['/:/host:ro']\n"), "zablokowana"},
		{"bind /run", svc("    volumes: ['/run/dbus/system_bus_socket:/s']\n"), "zablokowana"},
		{"bind /proc", svc("    volumes: ['/proc:/hostproc']\n"), "zablokowana"},
		{"bind ~", svc("    volumes: ['~/x:/y']\n"), "zablokowana"},
		{"bind ..", svc("    volumes: ['../x:/y']\n"), "poza katalog projektu"},
		{"bind ./../..", svc("    volumes: ['./a/../../x:/y']\n"), "poza katalog projektu"},
		{"bind ./..", svc("    volumes: ['./..:/y']\n"), "poza katalog projektu"},
		{"bind spacje", svc("    volumes: ['./a b:/y']\n"), "dozwolone litery"},
		{"bind specjalne", svc("    volumes: ['./a;b:/y']\n"), "dozwolone litery"},
		{"nazwany niezadeklarowany", svc("    volumes: ['dane:/y']\n"), "nie jest zadeklarowany"},
		{"anonimowy", svc("    volumes: ['/y']\n"), "anonimowe"},
		{"składnia długa", svc("    volumes:\n      - type: bind\n        source: /etc\n        target: /x\n"), "składnia rozszerzona"},
		{"opcja rbind", svc("    volumes: ['./a:/y:rbind']\n"), "nie jest wspierana"},
		{"driver_opts", svc("    volumes: ['d:/y']\n") + "volumes:\n  d:\n    driver: local\n    driver_opts: {type: none, o: bind, device: /etc}\n", "driver_opts"},
		{"external", svc("    volumes: ['d:/y']\n") + "volumes:\n  d:\n    external: true\n", "zablokowane"},
		{"ports", svc("    ports: ['8080:80']\n"), "publikowanie portów"},
		{"build", svc("    build: .\n"), "build"},
		{"env_file", svc("    env_file: .env\n"), "env_file"},
		{"entrypoint", svc("    entrypoint: /bin/sh\n"), "entrypoint"},
		{"healthcheck", svc("    healthcheck: {test: [CMD, true]}\n"), "healthcheck"},
		{"networks usługi", svc("    networks: [front]\n"), "networks"},
		{"networks top", svc("") + "networks:\n  front: {}\n", "networks"},
		{"secrets top", svc("") + "secrets:\n  s: {file: /etc/shadow}\n", "secrets"},
		{"nieznany klucz", svc("    wat: 1\n"), "nieznany"},
		{"interpolacja ${}", svc("    command: echo ${HOME}\n"), "interpolacja"},
		{"interpolacja $VAR", svc("    environment: {A: $HOME}\n"), "interpolacja"},
		{"env bez wartości", svc("    environment: [A]\n"), "bez wartości"},
		{"env null", svc("    environment: {A: }\n"), "bez wartości"},
		{"env zły klucz", svc("    environment: {'a b': c}\n"), "dozwolone"},
		{"env newline", svc("    environment: {A: \"x\\ny\"}\n"), "nowych linii"},
		{"depends nieznany", svc("    depends_on: [ghost]\n"), "nieznana usługa"},
		{"depends warunek", "services:\n  db: {image: x}\n  app:\n    image: y\n    depends_on:\n      db: {condition: service_healthy}\n", "service_started"},
		{"cykl", "services:\n  a: {image: x, depends_on: [b]}\n  b: {image: y, depends_on: [a]}\n", "cykl"},
		{"brak image", "services:\n  app:\n    command: x\n", "brak pola image"},
		{"zła nazwa usługi", "services:\n  App_1:\n    image: x\n", "nazwa usługi"},
		{"zły restart", svc("    restart: sometimes\n"), "dozwolone"},
		{"zły user", svc("    user: 'root; rm'\n"), "uid"},
		{"working_dir względny", svc("    working_dir: app\n"), "ścieżka"},
		{"komenda pusta arg", svc("    command: ['sh', '']\n"), "pusty"},
		{"obraz zły", "services:\n  app:\n    image: 'x y'\n", "obrazu"},
		{"pusty plik", "", "pusty"},
		{"brak services", "volumes: {}\n", "services"},
		{"services nie mapa", "services: [a, b]\n", "services"},
		{"nieznany klucz główny", "services:\n  a: {image: x}\nfoo: bar\n", "nieznany klucz najwyższego"},
	}
	for _, tc := range cases {
		res, err := ParseCompose("proj", []byte(tc.yaml))
		if !errors.Is(err, ErrInvalid) || res != nil {
			t.Errorf("%s: oczekiwano ErrInvalid, jest %v", tc.name, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: komunikat %q nie zawiera %q", tc.name, err.Error(), tc.want)
		}
	}
}

func TestParseComposeRejectsYAMLTricks(t *testing.T) {
	bomb := "a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\nservices:\n  s: {image: x}\n"
	deepOpen := strings.Repeat("[", 40) + strings.Repeat("]", 40)
	for name, y := range map[string]string{
		"alias":             "x-a: &a {image: x}\nservices:\n  s: *a\n",
		"kotwica":           "services:\n  s: &a {image: x}\n",
		"scalanie":          "x-base: &b {image: x}\nservices:\n  s:\n    <<: *b\n",
		"bomba":             bomb,
		"wiele dok":         "services:\n  s: {image: x}\n---\nservices:\n  t: {image: y}\n",
		"tag":               "services:\n  s: {image: !!binary eA==}\n",
		"tag własny":        "services:\n  s: !custom {image: x}\n",
		"głębia":            "services:\n  s:\n    image: x\n    command: " + deepOpen + "\n",
		"nie yaml":          "services: [unclosed\n",
		"binarne":           "services:\n  s: {image: \x00x}\n",
		"niepoprawny UTF-8": "services:\n  s: {image: \xff\xfe}\n",
	} {
		if _, err := ParseCompose("proj", []byte(y)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: oczekiwano ErrInvalid, jest %v", name, err)
		}
	}
	// za duży plik
	big := "services:\n  s: {image: x}\n# " + strings.Repeat("a", maxComposeBytes)
	if _, err := ParseCompose("proj", []byte(big)); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "za duży") {
		t.Errorf("duży plik: %v", err)
	}
	// za wiele węzłów
	var b strings.Builder
	b.WriteString("services:\n  s:\n    image: x\n    command: [")
	for i := 0; i < maxYAMLNodes+10; i++ {
		b.WriteString("a,")
	}
	b.WriteString("a]\n")
	if _, err := ParseCompose("proj", []byte(b.String())); !errors.Is(err, ErrInvalid) {
		t.Errorf("za wiele węzłów: %v", err)
	}
}

func TestParseComposeCollectsAllProblems(t *testing.T) {
	_, err := ParseCompose("proj", []byte("services:\n  a:\n    image: x\n    privileged: true\n    ports: ['1:1']\n    volumes: ['/etc:/e']\n"))
	if err == nil || !strings.Contains(err.Error(), "3 problemów") {
		t.Fatalf("%v", err)
	}
	for _, w := range []string{"privileged", "ports", "/etc"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("brak %q w komunikacie: %v", w, err)
		}
	}
}

func TestParseComposeMisc(t *testing.T) {
	res, err := ParseCompose("proj", []byte(`
version: "3.8"
name: ignorowane
x-ext: {a: b}
services:
  app:
    image: ghcr.io/org/app:1
    container_name: moj
    expose: ["80"]
    labels: {a: b}
    command: ["--port", 8080, true]
    environment: {N: 5, B: false, F: 1.5}
    working_dir: /srv
    user: "1000:1000"
    restart: "on-failure:3"
    depends_on:
      db: {condition: service_started}
  db:
    image: postgres
    restart: "no"
`))
	if err != nil {
		t.Fatal(err)
	}
	app := res.Containers[0]
	if app.Name != "proj-app" || app.Image != "ghcr.io/org/app:1" || !reflect.DeepEqual(app.Command, []string{"--port", "8080", "true"}) ||
		app.Env["N"] != "5" || app.Env["B"] != "false" || app.Env["F"] != "1.5" ||
		app.WorkDir != "/srv" || app.User != "1000:1000" || app.Restart != "on-failure" || !reflect.DeepEqual(app.DependsOn, []string{"proj-db"}) {
		t.Errorf("%+v", app)
	}
	if res.Containers[1].Restart != "no" {
		t.Errorf("restart no: %+v", res.Containers[1])
	}
	joined := strings.Join(res.Warnings, "|")
	for _, w := range []string{"version", "name", "container_name", "expose", "labels"} {
		if !strings.Contains(joined, w) {
			t.Errorf("brak ostrzeżenia o %q: %v", w, res.Warnings)
		}
	}
	// nazwy
	if _, err := ParseCompose("Bad_Name", []byte("services:\n  a: {image: x}\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("nazwa projektu: %v", err)
	}
	if _, err := ParseCompose("abcdefghijkl", []byte("services:\n  abcdefghijklmnopqr: {image: x}\n")); err != nil {
		t.Errorf("maksymalne długości powinny przejść: %v", err)
	}
	var many strings.Builder
	many.WriteString("services:\n")
	for i := 0; i < maxProjectServices+1; i++ {
		many.WriteString("  s" + string(rune('a'+i)) + ": {image: x}\n")
	}
	if _, err := ParseCompose("proj", []byte(many.String())); !errors.Is(err, ErrInvalid) {
		t.Errorf("za dużo usług: %v", err)
	}
}

// Wygenerowane dla projektu pliki muszą przejść przez prawdziwy Quadlet, a w żadnym z nich nie
// może się pojawić ścieżka hosta spoza katalogu projektu.
func TestComposeUnitsAcceptedByQuadletAndSafe(t *testing.T) {
	res, err := ParseCompose("wp", []byte(wordpressCompose))
	if err != nil {
		t.Fatal(err)
	}
	const home = "/home/alice"
	var all strings.Builder
	dir := filepath.Join(t.TempDir(), "u")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, networkFile("wp")), []byte(renderNetwork("wp")), 0o644)
	for _, c := range res.Containers {
		unit := renderQuadlet(c, home)
		all.WriteString(unit)
		os.WriteFile(filepath.Join(dir, unitFile(c.Name)), []byte(unit), 0o644)
	}
	for _, ln := range strings.Split(all.String(), "\n") {
		if !strings.HasPrefix(ln, "Volume=") {
			continue
		}
		src := strings.SplitN(strings.TrimPrefix(ln, "Volume="), ":", 2)[0]
		if strings.HasPrefix(src, "/") && !strings.HasPrefix(src, home+"/podhost/wp/") {
			t.Errorf("bind mount spoza katalogu projektu: %s", ln)
		}
	}
	if !strings.Contains(all.String(), "Volume=/home/alice/podhost/wp/themes:/var/www/html/wp-content/themes:ro") {
		t.Errorf("brak bind mounta projektu:\n%s", all.String())
	}
	bin := findQuadlet()
	if bin == "" {
		t.Skip("brak generatora Quadlet (podman)")
	}
	out, errOut := runQuadlet(t, bin, dir)
	for _, want := range []string{"podhost-wp-db.service", "podhost-wp-wordpress.service", "podhost-wp-debian.service", "podhost-wp-network.service"} {
		if !strings.Contains(out, "---"+want+"---") {
			t.Errorf("Quadlet nie wygenerował %s:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "converting") && strings.Contains(errOut, "unsupported") || strings.Contains(errOut, "error") {
		t.Errorf("Quadlet zgłosił błąd:\n%s", errOut)
	}
	for _, want := range []string{"--network-alias=db", "--network-alias=wordpress", "--interactive --tty", "--network=podhost-wp", "podhost-wp-network.service"} {
		if !strings.Contains(out, want) {
			t.Errorf("brak %q w wyniku Quadlet", want)
		}
	}
	_ = time.Now
}
