package agent

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A container command is an argument list (like `args` in Kubernetes): it is not
// interpreted by a shell, avoiding ambiguous quoting. The UI may provide a string,
// which SplitCommand parses using common shell quoting rules (quotes and backslashes).

const (
	maxCommandArgs = 64
	maxCommandArg  = 4096
)

// SplitCommand splits a command string into arguments: spaces separate arguments,
// single quotes are literal, double quotes allow \" \\ \$ \`, and outside quotes \x means x.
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
				return nil, invalidf("command: unmatched single quote")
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
				return nil, invalidf("command: unmatched double quote")
			}
			i = j
		case c == '\\':
			if i+1 >= len(r) {
				return nil, invalidf("command: trailing backslash")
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
		return invalidf("command: too many arguments (maximum %d)", maxCommandArgs)
	}
	for i, a := range args {
		switch {
		case a == "":
			return invalidf("command: argument %d is empty", i+1)
		case a == ";":
			// systemd treats a standalone ';' as a command separator; use sh -c '...'.
			return invalidf("command: a standalone ';' argument is not supported (use sh -c '...')")
		case len(a) > maxCommandArg:
			return invalidf("command: argument %d is too long (maximum %d)", i+1, maxCommandArg)
		case !utf8.ValidString(a):
			return invalidf("command: argument %d is not valid UTF-8", i+1)
		}
		for _, c := range a {
			if c < 0x20 || c == 0x7f {
				return invalidf("command: argument %d contains a control character (newline, tab, etc.)", i+1)
			}
		}
	}
	return nil
}

// quoteExec encodes an argument for an Exec= value in a Quadlet file: quotes,
// backslashes, and double quotes are escaped, as are $$ and %% (systemd expands
// $VAR and %specifiers in ExecStart). The encoding -> Quadlet -> systemd ExecStart
// parser round trip is tested against the real generator (see TestQuadletRoundTrip).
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

// ---------- environment variables ----------

const (
	maxEnvVars  = 50
	maxEnvValue = 4096
)

// validateEnv allows arbitrary values without line breaks or NUL because they are
// written to a mode-0600 --env-file rather than the unit file.
func validateEnv(env map[string]string) error {
	if len(env) > maxEnvVars {
		return invalidf("too many environment variables (maximum %d)", maxEnvVars)
	}
	for k, v := range env {
		if !envKeyRe.MatchString(k) {
			return invalidf("environment variable name %q: must match [A-Za-z_][A-Za-z0-9_]*", k)
		}
		if len(v) > maxEnvValue || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return invalidf("environment variable %s: expected UTF-8 text without newlines, up to %d bytes", k, maxEnvValue)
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
