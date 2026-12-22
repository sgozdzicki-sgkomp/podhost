package agent

import (
	"fmt"
	"strconv"
	"strings"
)

// Edycja /etc/subuid i /etc/subgid (format: nazwa:start:liczba).
//
// Zakres konta jest wyliczany deterministycznie, więc operacja jest idempotentna.
// Nie ma tu osobnej blokady pliku: wszystkie zmiany agenta są serializowane
// przez Manager.mu, a samą podmianę pliku robimy atomowo (rename). Równoległa
// ręczna edycja przez administratora (usermod/useradd) może się teoretycznie
// ścigać z agentem.

func splitLines(data []byte) []string {
	s := strings.TrimRight(string(data), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func joinLines(lines []string) []byte {
	if len(lines) == 0 {
		return nil
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func parseSubLine(line string) (name string, start, count uint64, ok bool) {
	f := strings.Split(line, ":")
	if len(f) != 3 {
		return "", 0, 0, false
	}
	s, err1 := strconv.ParseUint(f[1], 10, 64)
	c, err2 := strconv.ParseUint(f[2], 10, 64)
	if err1 != nil || err2 != nil {
		return "", 0, 0, false
	}
	return f[0], s, c, true
}

// ensureSubID gwarantuje, że `name` ma w pliku dokładnie jeden wpis start:count.
// Inne wpisy tego konta (np. dopisane automatycznie przez useradd) są usuwane.
// Jeśli zakres nachodzi na wpis innego konta, zwraca ErrConflict i nic nie zapisuje.
func ensureSubID(path, name string, start, count uint64) error {
	if count == 0 || start+count > maxSubID {
		return invalidf("zakres subid %d+%d poza dozwolonym przedziałem", start, count)
	}
	data, mode, err := readFileIfExists(path)
	if err != nil {
		return err
	}
	var out []string
	same, other := 0, 0
	for _, ln := range splitLines(data) {
		n, s, c, ok := parseSubLine(ln)
		if ok && n == name {
			if s == start && c == count {
				same++
			} else {
				other++
			}
			continue
		}
		if ok && s < start+count && start < s+c {
			return conflictf("zakres %d+%d nachodzi na wpis %q w %s", start, count, ln, path)
		}
		out = append(out, ln)
	}
	if same == 1 && other == 0 {
		return nil // już poprawnie
	}
	out = append(out, fmt.Sprintf("%s:%d:%d", name, start, count))
	return writeFileAtomic(path, joinLines(out), mode)
}

// removeSubID usuwa wszystkie wpisy konta; brak wpisu nie jest błędem.
func removeSubID(path, name string) error {
	data, mode, err := readFileIfExists(path)
	if err != nil {
		return err
	}
	var out []string
	removed := false
	for _, ln := range splitLines(data) {
		if n, _, _, ok := parseSubLine(ln); ok && n == name {
			removed = true
			continue
		}
		out = append(out, ln)
	}
	if !removed {
		return nil
	}
	return writeFileAtomic(path, joinLines(out), mode)
}
