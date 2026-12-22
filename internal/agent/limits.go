package agent

import (
	"fmt"
	"regexp"
	"strconv"
)

// Limits to limity zasobów nakładane na user-UID.slice (obejmują sesje SSH
// i wszystkie rootless kontenery danego konta).
type Limits struct {
	MemoryMax string `json:"memory_max,omitempty"` // np. "512M", "2G", "infinity"
	CPUQuota  string `json:"cpu_quota,omitempty"`  // np. "50%", "200%" (=2 rdzenie)
	TasksMax  string `json:"tasks_max,omitempty"`  // np. "512", "infinity"
	IOWeight  int    `json:"io_weight,omitempty"`  // 1..10000, domyślnie systemd ma 100
}

var (
	reMemory = regexp.MustCompile(`^([1-9][0-9]{0,11}[KMGT]?|infinity)$`)
	reCPU    = regexp.MustCompile(`^[1-9][0-9]{0,3}%$`)
	reTasks  = regexp.MustCompile(`^([1-9][0-9]{0,8}|infinity)$`)
)

func (l Limits) IsZero() bool { return l == Limits{} }

func (l Limits) Validate() error {
	if l.MemoryMax != "" && !reMemory.MatchString(l.MemoryMax) {
		return invalidf("memory_max %q: oczekiwano np. 512M, 2G albo infinity", l.MemoryMax)
	}
	if l.CPUQuota != "" && !reCPU.MatchString(l.CPUQuota) {
		return invalidf("cpu_quota %q: oczekiwano np. 50%% albo 200%%", l.CPUQuota)
	}
	if l.TasksMax != "" && !reTasks.MatchString(l.TasksMax) {
		return invalidf("tasks_max %q: oczekiwano liczby albo infinity", l.TasksMax)
	}
	if l.IOWeight != 0 && (l.IOWeight < 1 || l.IOWeight > 10000) {
		return invalidf("io_weight %d: dozwolone 1..10000", l.IOWeight)
	}
	return nil
}

// properties zwraca argumenty dla `systemctl set-property`, w stałej kolejności.
// Wartości przeszły wcześniej Validate, więc nie zawierają niczego poza [0-9A-Za-z%].
func (l Limits) properties() []string {
	var p []string
	if l.MemoryMax != "" {
		p = append(p, "MemoryMax="+l.MemoryMax)
	}
	if l.CPUQuota != "" {
		p = append(p, "CPUQuota="+l.CPUQuota)
	}
	if l.TasksMax != "" {
		p = append(p, "TasksMax="+l.TasksMax)
	}
	if l.IOWeight != 0 {
		p = append(p, "IOWeight="+strconv.Itoa(l.IOWeight))
	}
	return p
}

func sliceUnit(uid int) string { return fmt.Sprintf("user-%d.slice", uid) }
