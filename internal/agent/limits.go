package agent

import (
	"fmt"
	"regexp"
	"strconv"
)

// Limits are resource limits applied to user-UID.slice (including SSH sessions
// and all rootless containers belonging to that account).
type Limits struct {
	MemoryMax string `json:"memory_max,omitempty"` // e.g. "512M", "2G", "infinity"
	CPUQuota  string `json:"cpu_quota,omitempty"`  // e.g. "50%", "200%" (= 2 cores)
	TasksMax  string `json:"tasks_max,omitempty"`  // e.g. "512", "infinity"
	IOWeight  int    `json:"io_weight,omitempty"`  // 1..10000; systemd defaults to 100.
}

var (
	reMemory = regexp.MustCompile(`^([1-9][0-9]{0,11}[KMGT]?|infinity)$`)
	reCPU    = regexp.MustCompile(`^[1-9][0-9]{0,3}%$`)
	reTasks  = regexp.MustCompile(`^([1-9][0-9]{0,8}|infinity)$`)
)

func (l Limits) IsZero() bool { return l == Limits{} }

func (l Limits) Validate() error {
	if l.MemoryMax != "" && !reMemory.MatchString(l.MemoryMax) {
		return invalidf("memory_max %q: expected a value such as 512M, 2G, or infinity", l.MemoryMax)
	}
	if l.CPUQuota != "" && !reCPU.MatchString(l.CPUQuota) {
		return invalidf("cpu_quota %q: expected a value such as 50%% or 200%%", l.CPUQuota)
	}
	if l.TasksMax != "" && !reTasks.MatchString(l.TasksMax) {
		return invalidf("tasks_max %q: expected a number or infinity", l.TasksMax)
	}
	if l.IOWeight != 0 && (l.IOWeight < 1 || l.IOWeight > 10000) {
		return invalidf("io_weight %d: allowed range is 1–10000", l.IOWeight)
	}
	return nil
}

// properties returns arguments for `systemctl set-property` in a stable order.
// Values have already passed Validate and contain only [0-9A-Za-z%].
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
