package agent

import (
	"fmt"
	"strconv"
	"strings"
)

// Edycja /etc/subuid i /etc/subgid (format: nazwa:start:liczba).
//
// An account's range is calculated deterministically, making this operation idempotent.
// There is no separate file lock: agent changes are serialized by Manager.mu, and the
// file is replaced atomically (rename). A concurrent manual edit by an administrator
// (usermod/useradd) could theoretically race with the agent.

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

// ensureSubID ensures that `name` has exactly one start:count entry in the file.
// Other entries for this account (for example, those added automatically by useradd) are removed.
// If the range overlaps another account's entry, ErrConflict is returned and nothing is written.
func ensureSubID(path, name string, start, count uint64) error {
	if count == 0 || start+count > maxSubID {
		return invalidf("subid range %d+%d is outside the allowed range", start, count)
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
			return conflictf("range %d+%d overlaps entry %q in %s", start, count, ln, path)
		}
		out = append(out, ln)
	}
	if same == 1 && other == 0 {
		return nil // Already correct.
	}
	out = append(out, fmt.Sprintf("%s:%d:%d", name, start, count))
	return writeFileAtomic(path, joinLines(out), mode)
}

// removeSubID removes all entries for an account; a missing entry is not an error.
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
