package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestSplitCommand(t *testing.T) {
	ok := map[string][]string{
		`sleep infinity`:                       {"sleep", "infinity"},
		`  tail   -f /dev/null `:               {"tail", "-f", "/dev/null"},
		`sh -c 'while true; do sleep 1; done'`: {"sh", "-c", "while true; do sleep 1; done"},
		`sh -c "echo \"a b\" \$HOME"`:          {"sh", "-c", `echo "a b" $HOME`},
		`echo a\ b`:                            {"echo", "a b"},
		`echo ''`:                              {"echo", ""},
		`a"b c"d 'e f'g`:                       {"ab cd", "e fg"},
		"multi\nline  args":                    {"multi", "line", "args"},
		``:                                     nil,
		`"dwa słowa" żółć`:                     {"dwa słowa", "żółć"},
	}
	for in, want := range ok {
		got, err := SplitCommand(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`echo "niedomknięty`, `echo 'niedomknięty`, `echo \`} {
		if _, err := SplitCommand(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: oczekiwano ErrInvalid, jest %v", bad, err)
		}
	}
}

func TestValidateCommand(t *testing.T) {
	if err := validateCommand([]string{"sh", "-c", "echo ąę $X; ls 'a b'"}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", maxCommandArg+1)
	many := make([]string, maxCommandArgs+1)
	for i := range many {
		many[i] = "a"
	}
	for name, args := range map[string][]string{
		"pusty": {""}, "średnik": {";"}, "długi": {long}, "wiele": many,
		"newline": {"a\nb"}, "cr": {"a\rb"}, "tab": {"a\tb"}, "nul": {"a\x00b"}, "esc": {"\x1b[31m"}, "del": {"\x7f"},
		"utf8": {"\xff\xfe"},
	} {
		if err := validateCommand(args); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: oczekiwano ErrInvalid, jest %v", name, err)
		}
	}
}

func TestQuoteExec(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:    `"plain"`,
		`a b`:      `"a b"`,
		`say "hi"`: `"say \"hi\""`,
		`a\b`:      `"a\\b"`,
		`$HOME`:    `"$$HOME"`,
		`100%`:     `"100%%"`,
		`%h $$ %%`: `"%%h $$$$ %%%%"`,
	} {
		if got := quoteExec(in); got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
}

// systemdSplit odtwarza parsowanie wiersza ExecStart= przez systemd (UNQUOTE|CUNESCAPE),
// a następnie rozwinięcie $$ i %%. Służy do sprawdzenia, że kodowanie i dekodowanie są spójne.
func systemdSplit(s string) ([]string, error) {
	var out []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		var w strings.Builder
		var q byte
		for i < len(s) {
			c := s[i]
			if q == 0 && (c == ' ' || c == '\t') {
				break
			}
			switch {
			case (c == '"' || c == '\'') && (q == 0 || q == c):
				if q == c {
					q = 0
				} else {
					q = c
				}
				i++
			case c == '\\':
				if i+1 >= len(s) {
					return nil, errors.New("backslash na końcu")
				}
				e := s[i+1]
				i += 2
				switch e {
				case 'n':
					w.WriteByte('\n')
				case 't':
					w.WriteByte('\t')
				case 's':
					w.WriteByte(' ')
				case '\\', '"', '\'':
					w.WriteByte(e)
				default:
					return nil, errors.New("nieznana sekwencja \\" + string(e))
				}
			default:
				w.WriteByte(c)
				i++
			}
		}
		if q != 0 {
			return nil, errors.New("niedomknięty cudzysłów")
		}
		out = append(out, strings.NewReplacer("$$", "$", "%%", "%").Replace(w.String()))
	}
	return out, nil
}

var roundTripArgs = [][]string{
	{"sleep", "infinity"}, {"echo", "a b"}, {`x"y`}, {`a\b`}, {`a\\b`}, {`\"`}, {"100%"}, {"$HOME"}, {"${X}"},
	{"it's"}, {"a;b"}, {"# nie komentarz"}, {"é ü 日本"}, {"--flag=va lue"}, {"-n"}, {"@x"}, {" lead"}, {"trail "},
	{"$$"}, {"%%"}, {"%h"}, {"*"}, {"~"}, {"x=y"},
	{"sh", "-c", `while true; do echo "x $HOME 100%" >> /tmp/f; sleep 1; done`},
	{"a", "b c", `d"e`, `f\g`},
}

func TestExecLineRoundTrip(t *testing.T) {
	for _, args := range roundTripArgs {
		got, err := systemdSplit(execLine(args))
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Errorf("%q -> %q -> %q (%v)", args, execLine(args), got, err)
		}
	}
}

func findQuadlet() string {
	for _, p := range []string{"/usr/libexec/podman/quadlet", "/usr/lib/podman/quadlet"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func runQuadlet(t *testing.T, bin, dir string) (string, string) {
	t.Helper()
	cmd := exec.Command(bin, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	return stdout.String(), stderr.String()
}

// Prawdziwy generator Quadlet (jeśli jest zainstalowany): kodowanie komendy -> Quadlet -> parser
// ExecStart nie może zmienić argumentów, a wygenerowane pliki muszą być przez Quadlet przyjęte.
func TestQuadletRoundTrip(t *testing.T) {
	bin := findQuadlet()
	if bin == "" {
		t.Skip("brak generatora Quadlet (podman)")
	}
	re := regexp.MustCompile(`(?m)^ExecStart=.*? docker\.io/library/debian:trixie ?(.*)$`)
	for i, args := range roundTripArgs {
		dir := filepath.Join(t.TempDir(), "u")
		os.MkdirAll(dir, 0o755)
		unit := renderQuadlet(Container{Name: "rt", Image: "docker.io/library/debian:trixie", Command: args}, "/home/alice")
		os.WriteFile(filepath.Join(dir, "podhost-rt.container"), []byte(unit), 0o644)
		out, errOut := runQuadlet(t, bin, dir)
		m := re.FindStringSubmatch(out)
		if m == nil {
			t.Errorf("#%d %q: Quadlet odrzucił plik: %s", i, args, errOut)
			continue
		}
		got, err := systemdSplit(m[1])
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Errorf("#%d %q: po Quadlet %q -> %q (%v)", i, args, m[1], got, err)
		}
	}
}
