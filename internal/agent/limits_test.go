package agent

import (
	"errors"
	"reflect"
	"testing"
)

func TestLimitsValidate(t *testing.T) {
	ok := []Limits{
		{},
		{MemoryMax: "512M", CPUQuota: "50%", TasksMax: "256", IOWeight: 100},
		{MemoryMax: "infinity", TasksMax: "infinity"},
		{MemoryMax: "2G", CPUQuota: "400%", IOWeight: 10000},
	}
	for _, l := range ok {
		if err := l.Validate(); err != nil {
			t.Errorf("%+v: %v", l, err)
		}
	}
	bad := []Limits{
		{MemoryMax: "0"}, {MemoryMax: "-1M"}, {MemoryMax: "512 M"}, {MemoryMax: "1G; rm -rf /"},
		{CPUQuota: "0%"}, {CPUQuota: "50"}, {CPUQuota: "99999%"},
		{TasksMax: "0"}, {TasksMax: "abc"}, {TasksMax: "1 2"},
		{IOWeight: -1}, {IOWeight: 10001},
	}
	for _, l := range bad {
		if err := l.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: expected ErrInvalid, got %v", l, err)
		}
	}
}

func TestLimitsProperties(t *testing.T) {
	l := Limits{MemoryMax: "512M", CPUQuota: "50%", TasksMax: "256", IOWeight: 100}
	want := []string{"MemoryMax=512M", "CPUQuota=50%", "TasksMax=256", "IOWeight=100"}
	if got := l.properties(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if len((Limits{}).properties()) != 0 {
		t.Error("empty limits should produce no properties")
	}
}

func TestConfigValidate(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SubIDBase = 50000 // nachodzi na zakres UID
	if c.Validate() == nil {
		t.Error("expected an error: SubIDBase <= UIDMax")
	}
	c = DefaultConfig()
	c.UIDMax = 4000000 // The subuid range would exceed 2^32.
	c.SubIDBase = 4100000
	if c.Validate() == nil {
		t.Error("expected an error: subuid range overflow")
	}
	cfg, err := ConfigFromEnv(func(k string) string {
		return map[string]string{"PODHOST_UID_MIN": "20000", "PODHOST_HOME_BASE": "/srv/home"}[k]
	})
	if err != nil || cfg.UIDMin != 20000 || cfg.HomeBase != "/srv/home" {
		t.Fatalf("%+v %v", cfg, err)
	}
}
