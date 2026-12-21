package system

import (
	"io/fs"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
)

type Cgroups struct {
	Memory *CgroupMemory `json:"memory,omitempty"`
	CPU    *CgroupCPU    `json:"cpu,omitempty"`
}

type CgroupMemory struct {
	Version    int     `json:"version"`
	UsageBytes *uint64 `json:"usageBytes,omitempty"`
	LimitBytes *uint64 `json:"limitBytes,omitempty"`
	LimitIsMax bool    `json:"limitIsMax,omitempty"`
}

type CgroupCPU struct {
	Version    int      `json:"version"`
	QuotaCores *float64 `json:"quotaCores,omitempty"`
	QuotaIsMax bool     `json:"quotaIsMax,omitempty"`
}

type cgroupMount struct {
	root, point, controllers string
	version                  int
}

func readCgroups(files fs.FS) Cgroups {
	var result Cgroups
	groups, err := fs.ReadFile(files, "proc/self/cgroup")
	if err != nil {
		return result
	}
	info, err := fs.ReadFile(files, "proc/self/mountinfo")
	if err != nil {
		return result
	}
	mounts := cgroupMounts(string(info))
	membership := make(map[string]string)
	for line := range strings.SplitSeq(string(groups), "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 || !absoluteCleanPath(fields[2]) {
			continue
		}
		for controller := range strings.SplitSeq(fields[1], ",") {
			membership[controller] = fields[2]
		}
	}

	if dir, version := cgroupDirectory(mounts, membership, "memory"); version != 0 {
		result.Memory = readCgroupMemory(files, dir, version)
	}
	if dir, version := cgroupDirectory(mounts, membership, "cpu"); version != 0 {
		result.CPU = readCgroupCPU(files, dir, version)
	}
	return result
}

func cgroupMounts(info string) []cgroupMount {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var mounts []cgroupMount
	for line := range strings.SplitSeq(info, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		fields, details := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 6 || len(details) != 3 {
			continue
		}
		root, point := unescape.Replace(fields[3]), unescape.Replace(fields[4])
		if !absoluteCleanPath(root) || !absoluteCleanPath(point) {
			continue
		}
		switch details[0] {
		case "cgroup":
			mounts = append(mounts, cgroupMount{root, point, details[2], 1})
		case "cgroup2":
			mounts = append(mounts, cgroupMount{root, point, "", 2})
		}
	}
	return mounts
}

func absoluteCleanPath(value string) bool {
	return strings.HasPrefix(value, "/") && path.Clean(value) == value
}

func cgroupDirectory(mounts []cgroupMount, membership map[string]string, controller string) (string, int) {
	group, legacy := membership[controller]
	version := 1
	if !legacy {
		group, version = membership[""], 2
	}
	if group == "" {
		return "", 0
	}

	bestRoot, bestDirectory := "", ""
	for _, mount := range mounts {
		if mount.version != version || (legacy && !strings.Contains(","+mount.controllers+",", ","+controller+",")) {
			continue
		}
		if group != mount.root && !strings.HasPrefix(group, strings.TrimSuffix(mount.root, "/")+"/") {
			continue
		}
		if len(mount.root) > len(bestRoot) {
			bestRoot = mount.root
			bestDirectory = strings.TrimPrefix(path.Join(mount.point, strings.TrimPrefix(group, mount.root)), "/")
		}
	}
	if bestRoot == "" {
		return "", 0
	}
	return bestDirectory, version
}

func readCgroupMemory(files fs.FS, dir string, version int) *CgroupMemory {
	usageFile, limitFile := "memory.current", "memory.max"
	if version == 1 {
		usageFile, limitFile = "memory.usage_in_bytes", "memory.limit_in_bytes"
	}
	memory := &CgroupMemory{Version: version, UsageBytes: readUint(files, dir, usageFile)}
	limit := readValue(files, dir, limitFile)
	if version == 2 && limit == "max" {
		memory.LimitIsMax = true
	} else if value, err := strconv.ParseUint(limit, 10, 64); err == nil {
		unlimited := uint64(math.MaxInt) / uint64(os.Getpagesize()) * uint64(os.Getpagesize())
		if version == 1 && value == unlimited {
			memory.LimitIsMax = true
		} else {
			memory.LimitBytes = &value
		}
	}
	if memory.UsageBytes == nil && memory.LimitBytes == nil && !memory.LimitIsMax {
		return nil
	}
	return memory
}

func readCgroupCPU(files fs.FS, dir string, version int) *CgroupCPU {
	var quota, period string
	if version == 1 {
		quota = readValue(files, dir, "cpu.cfs_quota_us")
		period = readValue(files, dir, "cpu.cfs_period_us")
	} else {
		fields := strings.Fields(readValue(files, dir, "cpu.max"))
		if len(fields) != 2 {
			return nil
		}
		quota, period = fields[0], fields[1]
	}

	periodValue, err := strconv.ParseUint(period, 10, 64)
	if err != nil || periodValue == 0 {
		return nil
	}
	if (version == 1 && quota == "-1") || (version == 2 && quota == "max") {
		return &CgroupCPU{Version: version, QuotaIsMax: true}
	}
	quotaValue, err := strconv.ParseUint(quota, 10, 64)
	if err != nil || quotaValue == 0 {
		return nil
	}
	cores := float64(quotaValue) / float64(periodValue)
	return &CgroupCPU{Version: version, QuotaCores: &cores}
}

func readValue(files fs.FS, dir, name string) string {
	data, err := fs.ReadFile(files, path.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readUint(files fs.FS, dir, name string) *uint64 {
	value, err := strconv.ParseUint(readValue(files, dir, name), 10, 64)
	if err != nil {
		return nil
	}
	return &value
}
