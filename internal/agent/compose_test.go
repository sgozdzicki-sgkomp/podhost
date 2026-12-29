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
		t.Errorf("$$ should produce $, while special characters are preserved: %q", db.Env["MARIADB_PASSWORD"])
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
		{"bind /etc", svc("    volumes: ['/etc:/host-etc']\n"), "blocked for security"},
		{"bind /", svc("    volumes: ['/:/host:ro']\n"), "blocked for security"},
		{"bind /run", svc("    volumes: ['/run/dbus/system_bus_socket:/s']\n"), "blocked for security"},
		{"bind /proc", svc("    volumes: ['/proc:/hostproc']\n"), "blocked for security"},
		{"bind ~", svc("    volumes: ['~/x:/y']\n"), "blocked for security"},
		{"bind ..", svc("    volumes: ['../x:/y']\n"), "outside the project directory"},
		{"bind ./../..", svc("    volumes: ['./a/../../x:/y']\n"), "outside the project directory"},
		{"bind ./..", svc("    volumes: ['./..:/y']\n"), "outside the project directory"},
		{"bind spaces", svc("    volumes: ['./a b:/y']\n"), "only letters"},
		{"bind special characters", svc("    volumes: ['./a;b:/y']\n"), "only letters"},
		{"undeclared named volume", svc("    volumes: ['dane:/y']\n"), "not declared"},
		{"anonymous volume", svc("    volumes: ['/y']\n"), "anonymous"},
		{"long syntax", svc("    volumes:\n      - type: bind\n        source: /etc\n        target: /x\n"), "long syntax"},
		{"rbind option", svc("    volumes: ['./a:/y:rbind']\n"), "not supported"},
		{"driver_opts", svc("    volumes: ['d:/y']\n") + "volumes:\n  d:\n    driver: local\n    driver_opts: {type: none, o: bind, device: /etc}\n", "driver_opts"},
		{"external volume options", svc("    volumes: ['d:/y']\n") + "volumes:\n  d:\n    external: true\n    name: outside\n", "only external: true"},
		{"ports", svc("    ports: ['8080:80']\n"), "port publishing"},
		{"build", svc("    build: .\n"), "build"},
		{"env_file", svc("    env_file: .env\n"), "env_file"},
		{"entrypoint", svc("    entrypoint: /bin/sh\n"), "entrypoint"},
		{"healthcheck", svc("    healthcheck: {test: [CMD, true]}\n"), "healthcheck"},
		{"service networks", svc("    networks: [front]\n"), "networks"},
		{"networks top", svc("") + "networks:\n  front: {}\n", "networks"},
		{"secrets top", svc("") + "secrets:\n  s: {file: /etc/shadow}\n", "secrets"},
		{"unknown key", svc("    wat: 1\n"), "unknown or unsupported"},
		{"${} interpolation", svc("    command: echo ${HOME}\n"), "variable interpolation"},
		{"$VAR interpolation", svc("    environment: {A: $HOME}\n"), "variable interpolation"},
		{"env without value", svc("    environment: [A]\n"), "without values"},
		{"env null", svc("    environment: {A: }\n"), "without values"},
		{"invalid env key", svc("    environment: {'a b': c}\n"), "must match"},
		{"env newline", svc("    environment: {A: \"x\\ny\"}\n"), "without newlines"},
		{"unknown dependency", svc("    depends_on: [ghost]\n"), "unknown service"},
		{"depends warunek", "services:\n  db: {image: x}\n  app:\n    image: y\n    depends_on:\n      db: {condition: service_healthy}\n", "service_started"},
		{"dependency cycle", "services:\n  a: {image: x, depends_on: [b]}\n  b: {image: y, depends_on: [a]}\n", "dependency cycle"},
		{"missing image", "services:\n  app:\n    command: x\n", "missing image field"},
		{"invalid service name", "services:\n  App_1:\n    image: x\n", "service name"},
		{"invalid restart", svc("    restart: sometimes\n"), "allowed values"},
		{"invalid user", svc("    user: 'root; rm'\n"), "uid"},
		{"relative working_dir", svc("    working_dir: app\n"), "path"},
		{"empty command argument", svc("    command: ['sh', '']\n"), "is empty"},
		{"invalid image", "services:\n  app:\n    image: 'x y'\n", "invalid image"},
		{"empty file", "", "empty"},
		{"missing services", "volumes: {}\n", "services"},
		{"services is not a map", "services: [a, b]\n", "services"},
		{"unknown top-level key", "services:\n  a: {image: x}\nfoo: bar\n", "unknown top-level"},
	}
	for _, tc := range cases {
		res, err := ParseCompose("proj", []byte(tc.yaml))
		if !errors.Is(err, ErrInvalid) || res != nil {
			t.Errorf("%s: expected ErrInvalid, got %v", tc.name, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not contain %q", tc.name, err.Error(), tc.want)
		}
	}
}

func TestParseComposeRejectsYAMLTricks(t *testing.T) {
	bomb := "a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\nservices:\n  s: {image: x}\n"
	deepOpen := strings.Repeat("[", 40) + strings.Repeat("]", 40)
	for name, y := range map[string]string{
		"alias":              "x-a: &a {image: x}\nservices:\n  s: *a\n",
		"anchor":             "services:\n  s: &a {image: x}\n",
		"merge":              "x-base: &b {image: x}\nservices:\n  s:\n    <<: *b\n",
		"expansion bomb":     bomb,
		"multiple documents": "services:\n  s: {image: x}\n---\nservices:\n  t: {image: y}\n",
		"tag":                "services:\n  s: {image: !!binary eA==}\n",
		"custom tag":         "services:\n  s: !custom {image: x}\n",
		"depth":              "services:\n  s:\n    image: x\n    command: " + deepOpen + "\n",
		"invalid YAML":       "services: [unclosed\n",
		"binary data":        "services:\n  s: {image: \x00x}\n",
		"invalid UTF-8":      "services:\n  s: {image: \xff\xfe}\n",
	} {
		if _, err := ParseCompose("proj", []byte(y)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
	// Oversized file.
	big := "services:\n  s: {image: x}\n# " + strings.Repeat("a", maxComposeBytes)
	if _, err := ParseCompose("proj", []byte(big)); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversized file: %v", err)
	}
	// Too many nodes.
	var b strings.Builder
	b.WriteString("services:\n  s:\n    image: x\n    command: [")
	for i := 0; i < maxYAMLNodes+10; i++ {
		b.WriteString("a,")
	}
	b.WriteString("a]\n")
	if _, err := ParseCompose("proj", []byte(b.String())); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many nodes: %v", err)
	}
}

func TestParseComposeCollectsAllProblems(t *testing.T) {
	_, err := ParseCompose("proj", []byte("services:\n  a:\n    image: x\n    privileged: true\n    ports: ['1:1']\n    volumes: ['/etc:/e']\n"))
	if err == nil || !strings.Contains(err.Error(), "found 3 problem") {
		t.Fatalf("%v", err)
	}
	for _, w := range []string{"privileged", "ports", "/etc"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in error: %v", w, err)
		}
	}
}

func TestParseComposeMisc(t *testing.T) {
	res, err := ParseCompose("proj", []byte(`
version: "3.8"
name: ignored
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
			t.Errorf("missing warning for %q: %v", w, res.Warnings)
		}
	}
	// nazwy
	if _, err := ParseCompose("Bad_Name", []byte("services:\n  a: {image: x}\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("project name: %v", err)
	}
	if _, err := ParseCompose("abcdefghijkl", []byte("services:\n  abcdefghijklmnopqr: {image: x}\n")); err != nil {
		t.Errorf("maximum allowed lengths should pass: %v", err)
	}
	var many strings.Builder
	many.WriteString("services:\n")
	for i := 0; i < maxProjectServices+1; i++ {
		many.WriteString("  s" + string(rune('a'+i)) + ": {image: x}\n")
	}
	if _, err := ParseCompose("proj", []byte(many.String())); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many services: %v", err)
	}
}

func TestParseComposeAccountSharedVolume(t *testing.T) {
	data := []byte("services:\n  web:\n    image: nginx\n    volumes: ['shared-data:/srv/data']\nvolumes:\n  shared-data:\n    external: true\n")
	res, err := ParseCompose("site", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Volumes) != 0 {
		t.Fatalf("external account storage must not be project-owned: %v", res.Volumes)
	}
	if len(res.Containers) != 1 || len(res.Containers[0].Mounts) != 1 {
		t.Fatalf("expected one shared mount: %+v", res.Containers)
	}
	mount := res.Containers[0].Mounts[0]
	if mount.Kind != "volume" || mount.Source != "podhost-shared_shared-data" || mount.SharedVolume != "shared-data" || mount.Target != "/srv/data" {
		t.Fatalf("unexpected shared mount: %+v", mount)
	}
}

// Files generated for a project must pass the real Quadlet generator and must not
// contain host paths outside the project directory.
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
			t.Errorf("bind mount outside the project directory: %s", ln)
		}
	}
	if !strings.Contains(all.String(), "Volume=/home/alice/podhost/wp/themes:/var/www/html/wp-content/themes:ro") {
		t.Errorf("missing project bind mount:\n%s", all.String())
	}
	bin := findQuadlet()
	if bin == "" {
		t.Skip("Quadlet generator is unavailable (Podman)")
	}
	out, errOut := runQuadlet(t, bin, dir)
	for _, want := range []string{"podhost-wp-db.service", "podhost-wp-wordpress.service", "podhost-wp-debian.service", "podhost-wp-network.service"} {
		if !strings.Contains(out, "---"+want+"---") {
			t.Errorf("Quadlet did not generate %s:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "converting") && strings.Contains(errOut, "unsupported") || strings.Contains(errOut, "error") {
		t.Errorf("Quadlet reported an error:\n%s", errOut)
	}
	for _, want := range []string{"--network-alias=db", "--network-alias=wordpress", "--interactive --tty", "--network=podhost-wp", "podhost-wp-network.service"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in Quadlet output", want)
		}
	}
	_ = time.Now
}
