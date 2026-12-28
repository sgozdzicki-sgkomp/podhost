package agent

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Komenda kontenera to lista argumentów (jak `args` w Kubernetesie): bez powłoki
// i bez niejednoznaczności cytowania. Interfejs może podać napis, który SplitCommand
// rozbija według zwykłych reguł powłoki (apostrofy, cudzysłowy, backslash).

const (
	maxCommandArgs = 64
	maxCommandArg  = 4096
)

// SplitCommand rozbija napis na argumenty: spacje rozdzielają, '...' jest dosłowne,
// "..." dopuszcza \" \\ \$ \`, a poza cudzysłowami \x oznacza znak x.
func SplitCommand(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inWord := false
	r := []rune(s)
	for i := 0; i < len(r); i++ {
		switch c := r[i]; {
		case c == '\'':
			inWord = true
			j := i + 1
			for j < len(r) && r[j] != '\'' {
				cur.WriteRune(r[j])
				j++
			}
			if j >= len(r) {
				return nil, invalidf("komenda: niedomknięty apostrof")
			}
			i = j
		case c == '"':
			inWord = true
			j := i + 1
			for j < len(r) && r[j] != '"' {
				if r[j] == '\\' && j+1 < len(r) && strings.ContainsRune("\"\\$`", r[j+1]) {
					j++
				}
				cur.WriteRune(r[j])
				j++
			}
			if j >= len(r) {
				return nil, invalidf("komenda: niedomknięty cudzysłów")
			}
			i = j
		case c == '\\':
			if i+1 >= len(r) {
				return nil, invalidf("komenda: backslash na końcu")
			}
			i++
			cur.WriteRune(r[i])
			inWord = true
		case unicode.IsSpace(c):
			if inWord {
				args = append(args, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	if inWord {
		args = append(args, cur.String())
	}
	return args, nil
}

func validateCommand(args []string) error {
	if len(args) > maxCommandArgs {
		return invalidf("komenda: za dużo argumentów (max %d)", maxCommandArgs)
	}
	for i, a := range args {
		switch {
		case a == "":
			return invalidf("komenda: argument %d jest pusty", i+1)
		case a == ";":
			// systemd traktuje samotny ';' jako separator poleceń; użyj sh -c '...'
			return invalidf("komenda: samotny argument ';' nie jest wspierany (użyj sh -c '...')")
		case len(a) > maxCommandArg:
			return invalidf("komenda: argument %d jest za długi (max %d)", i+1, maxCommandArg)
		case !utf8.ValidString(a):
			return invalidf("komenda: argument %d nie jest poprawnym UTF-8", i+1)
		}
		for _, c := range a {
			if c < 0x20 || c == 0x7f {
				return invalidf("komenda: argument %d zawiera znak sterujący (nowa linia, tabulator itp.)", i+1)
			}
		}
	}
	return nil
}

// quoteExec koduje argument dla wartości Exec= w pliku Quadlet: cudzysłowy, escape'owane
// \ i ", a także $$ i %% (systemd rozwija $VAR i %specyfikatory także w ExecStart).
// Pętla zakodowanie -> Quadlet -> parser ExecStart systemd jest sprawdzona na prawdziwym
// generatorze (patrz TestQuadletRoundTrip).
func quoteExec(a string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(a) + `"`
}

func execLine(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = quoteExec(a)
	}
	return strings.Join(q, " ")
}

// ---------- zmienne środowiskowe ----------

const (
	maxEnvVars  = 50
	maxEnvValue = 4096
)

// validateEnv: wartości trafiają do pliku --env-file (nie do pliku unitu), więc dozwolony jest
// dowolny tekst bez znaków końca linii i NUL. Plik ma tryb 0600.
func validateEnv(env map[string]string) error {
	if len(env) > maxEnvVars {
		return invalidf("za dużo zmiennych środowiskowych (max %d)", maxEnvVars)
	}
	for k, v := range env {
		if !envKeyRe.MatchString(k) {
			return invalidf("nazwa zmiennej %q: dozwolone [A-Za-z_][A-Za-z0-9_]*", k)
		}
		if len(v) > maxEnvValue || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return invalidf("wartość zmiennej %s: tekst UTF-8 bez nowych linii, do %d bajtów", k, maxEnvValue)
		}
	}
	return nil
}

func renderEnvFile(env map[string]string) string {
	keys := sortedKeys(env)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, env[k])
	}
	return b.String()
}
