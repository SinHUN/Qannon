package system

import (
	"fmt"
	"math"
	"os"
	"testing"
	"testing/fstest"
	"time"
)

func TestCgroupV2ResolvesMountRoot(t *testing.T) {
	files := fstest.MapFS{
		"proc/self/cgroup":                    {Data: []byte("0::/services/qannon\n")},
		"proc/self/mountinfo":                 {Data: []byte("31 20 0:27 /services /sys/fs/cgroup ro - cgroup2 cgroup rw\n")},
		"sys/fs/cgroup/qannon/memory.current": {Data: []byte("12345\n")},
		"sys/fs/cgroup/qannon/memory.max":     {Data: []byte("max\n")},
		"sys/fs/cgroup/qannon/cpu.max":        {Data: []byte("50000 100000\n")},
	}
	groups := readCgroups(files)
	if m := groups.Memory; m == nil || m.Version != 2 || m.UsageBytes == nil || *m.UsageBytes != 12345 || !m.LimitIsMax || m.LimitBytes != nil {
		t.Fatalf("unexpected memory group: %+v", m)
	}
	if c := groups.CPU; c == nil || c.Version != 2 || c.QuotaCores == nil || *c.QuotaCores != 0.5 {
		t.Fatalf("unexpected CPU group: %+v", c)
	}
}

func TestCgroupHybridUsesControllerMembership(t *testing.T) {
	files := fstest.MapFS{
		"proc/self/cgroup": {Data: []byte("4:memory:/task\n0::/\n")},
		"proc/self/mountinfo": {Data: []byte(
			"31 20 0:27 / /sys/fs/cgroup/memory ro - cgroup memory rw,memory\n" +
				"32 20 0:28 / /sys/fs/cgroup/unified ro - cgroup2 cgroup rw\n",
		)},
		"sys/fs/cgroup/memory/task/memory.usage_in_bytes": {Data: []byte("bad reading\n")},
		"sys/fs/cgroup/memory/task/memory.limit_in_bytes": {Data: []byte(fmt.Sprint(math.MaxInt / os.Getpagesize() * os.Getpagesize()))},
		"sys/fs/cgroup/unified/cpu.max":                   {Data: []byte("max 100000\n")},
		"sys/fs/cgroup/unified/memory.current":            {Data: []byte("500\n")},
	}
	groups := readCgroups(files)
	if m := groups.Memory; m == nil || m.Version != 1 || m.UsageBytes != nil || m.LimitBytes != nil || !m.LimitIsMax {
		t.Fatalf("unexpected memory group: %+v", m)
	}
	if c := groups.CPU; c == nil || c.Version != 2 || !c.QuotaIsMax || c.QuotaCores != nil {
		t.Fatalf("unexpected CPU group: %+v", c)
	}
}

func TestCgroupV1FiniteLimits(t *testing.T) {
	files := fstest.MapFS{
		"proc/self/cgroup": {Data: []byte("4:memory:/\n5:cpu,cpuacct:/\n")},
		"proc/self/mountinfo": {Data: []byte(
			"31 20 0:27 / /sys/fs/cgroup/memory ro - cgroup memory rw,memory\n" +
				"32 20 0:28 / /sys/fs/cgroup/cpu ro - cgroup cpu rw,cpu,cpuacct\n",
		)},
		"sys/fs/cgroup/memory/memory.usage_in_bytes": {Data: []byte("42\n")},
		"sys/fs/cgroup/memory/memory.limit_in_bytes": {Data: []byte("67108864\n")},
		"sys/fs/cgroup/cpu/cpu.cfs_quota_us":         {Data: []byte("25000\n")},
		"sys/fs/cgroup/cpu/cpu.cfs_period_us":        {Data: []byte("100000\n")},
	}
	groups := readCgroups(files)
	if m := groups.Memory; m == nil || m.Version != 1 || m.LimitBytes == nil || *m.LimitBytes != 67108864 {
		t.Fatalf("unexpected memory group: %+v", m)
	}
	if c := groups.CPU; c == nil || c.Version != 1 || c.QuotaCores == nil || *c.QuotaCores != 0.25 {
		t.Fatalf("unexpected CPU group: %+v", c)
	}
}

func TestCgroupDoesNotSubstituteUnrelatedMount(t *testing.T) {
	files := fstest.MapFS{
		"proc/self/cgroup":             {Data: []byte("0::/services-other\n")},
		"proc/self/mountinfo":          {Data: []byte("31 20 0:27 /services /sys/fs/cgroup ro - cgroup2 cgroup rw\n")},
		"sys/fs/cgroup/memory.current": {Data: []byte("12345\n")},
		"sys/fs/cgroup/memory.max":     {Data: []byte("max\n")},
		"sys/fs/cgroup/cpu.max":        {Data: []byte("50000 100000\n")},
	}
	if groups := readCgroups(files); groups.Memory != nil || groups.CPU != nil {
		t.Fatalf("reported unrelated scope: %+v", groups)
	}
}

func TestCPUPercentUsesOneLogicalCPU(t *testing.T) {
	previous, current := 2.0, 5.0
	value := cpuPercent(&previous, &current, time.Second)
	if value == nil || *value != 300 {
		t.Fatalf("expected 300%% of one logical CPU, got %v", value)
	}
	if reset := cpuPercent(&current, &previous, time.Second); reset != nil {
		t.Fatalf("reported invalid sample: %v", *reset)
	}
}
