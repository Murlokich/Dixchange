package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// hwCounter is one event counted by the CPU (or, for the scheduler events, by the kernel) for the replay's thread.
type hwCounter struct {
	name   string
	typ    uint32
	config uint64
	pmu    bool // a hardware event: opened on the P-core counter unit (see corePMU)
}

// hardwareCounters are the CPU's events, in one group, so they are switched and read together; the six fit the
// P-core's programmable counters at once. Only user-space work is counted: the kernel's (page faults, system calls) is
// not.
func hardwareCounters() []hwCounter {
	cacheMiss := func(cache uint64) uint64 {
		return cache | unix.PERF_COUNT_HW_CACHE_OP_READ<<8 | unix.PERF_COUNT_HW_CACHE_RESULT_MISS<<16
	}
	return []hwCounter{
		{"hw_cycles", unix.PERF_TYPE_HARDWARE, unix.PERF_COUNT_HW_CPU_CYCLES, true},
		{"hw_instructions", unix.PERF_TYPE_HARDWARE, unix.PERF_COUNT_HW_INSTRUCTIONS, true},
		{"hw_l1d_load_misses", unix.PERF_TYPE_HW_CACHE, cacheMiss(unix.PERF_COUNT_HW_CACHE_L1D), true},
		{"hw_llc_load_misses", unix.PERF_TYPE_HW_CACHE, cacheMiss(unix.PERF_COUNT_HW_CACHE_LL), true},
		{"hw_dtlb_load_misses", unix.PERF_TYPE_HW_CACHE, cacheMiss(unix.PERF_COUNT_HW_CACHE_DTLB), true},
		{"hw_branch_misses", unix.PERF_TYPE_HARDWARE, unix.PERF_COUNT_HW_BRANCH_MISSES, true},
	}
}

// schedulerCounters are the kernel's scheduler events for the replay's thread, in their own group: how often it was
// taken off its core and how often it moved to another one. Both happen in the kernel, so this group counts kernel
// work too (a user-space-only count is always 0), which needs kernel.perf_event_paranoid 1 or lower; with 2 only the
// hardware group opens.
func schedulerCounters() []hwCounter {
	return []hwCounter{
		{"sched_cpu_migrations", unix.PERF_TYPE_SOFTWARE, unix.PERF_COUNT_SW_CPU_MIGRATIONS, false},
		{"sched_context_switches", unix.PERF_TYPE_SOFTWARE, unix.PERF_COUNT_SW_CONTEXT_SWITCHES, false},
	}
}

// corePMUPath holds the kernel's type number of the P-core counter unit on a CPU with P-cores and E-cores (Intel
// hybrid), which have separate counter units with different event codes.
const corePMUPath = "/sys/bus/event_source/devices/cpu_core/type"

// corePMU returns the P-core counter unit's type, to be put into the upper half of a hardware event's config (the
// kernel's "extended type", Linux 6.0+); 0 on a CPU without the split, where the kernel picks the only unit. bench runs
// on the P-cores (taskset), so the P-core unit sees all of the replay's work.
func corePMU() (uint64, error) {
	data, err := os.ReadFile(corePMUPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
}

// hwGroup is an open group of counters for the calling OS thread. The kernel moves them with the thread: they count
// only while it runs, on whichever core. The caller must keep the measured goroutine on that thread
// (runtime.LockOSThread), or its work on other threads goes uncounted.
type hwGroup struct {
	counters []hwCounter
	fds      []int // fds[0] is the group leader
	buf      []byte
}

// openHWGroup opens the counters as one group, disabled, for the calling thread. It fails if the kernel does not allow
// it (kernel.perf_event_paranoid: 2 or lower for hardware events, 1 or lower for the scheduler ones) or an event does
// not exist on this CPU. Hardware events count user space only, the scheduler events the kernel too.
func openHWGroup(counters []hwCounter) (*hwGroup, error) {
	pmu, err := corePMU()
	if err != nil {
		return nil, fmt.Errorf("counter unit of the P-cores: %w", err)
	}
	g := &hwGroup{counters: counters}
	for i, c := range g.counters {
		attr := unix.PerfEventAttr{
			Type:        c.typ,
			Size:        uint32(unsafe.Sizeof(unix.PerfEventAttr{})),
			Config:      c.config,
			Read_format: unix.PERF_FORMAT_GROUP | unix.PERF_FORMAT_TOTAL_TIME_ENABLED | unix.PERF_FORMAT_TOTAL_TIME_RUNNING,
			Bits:        unix.PerfBitExcludeHv,
		}
		if c.pmu {
			attr.Config |= pmu << 32 //nolint:mnd // the extended type sits in the upper 32 bits of config
			attr.Bits |= unix.PerfBitExcludeKernel
		}
		leader := -1
		if i == 0 {
			attr.Bits |= unix.PerfBitDisabled // the whole group starts disabled
		} else {
			leader = g.fds[0]
		}
		fd, err := unix.PerfEventOpen(&attr, 0, -1, leader, unix.PERF_FLAG_FD_CLOEXEC)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("open counter %s: %w", c.name, err), g.close())
		}
		g.fds = append(g.fds, fd)
	}
	// read_format GROUP | TIME_ENABLED | TIME_RUNNING: the number of counters, the two times, then one value each.
	g.buf = make([]byte, 8*(3+len(g.counters))) //nolint:mnd // 8-byte words
	return g, nil
}

// enable switches the whole group on; disable switches it off. The counts add up over every enabled stretch. On a nil
// group (the counters could not be opened) enable, disable and close do nothing.
func (g *hwGroup) enable() error {
	if g == nil {
		return nil
	}
	return unix.IoctlSetInt(g.fds[0], unix.PERF_EVENT_IOC_ENABLE, unix.PERF_IOC_FLAG_GROUP)
}

func (g *hwGroup) disable() error {
	if g == nil {
		return nil
	}
	return unix.IoctlSetInt(g.fds[0], unix.PERF_EVENT_IOC_DISABLE, unix.PERF_IOC_FLAG_GROUP)
}

// metrics reads the group's totals. It fails if the counters were not running all the time they were enabled: the
// kernel then shared them with other events in turns and scales the values, or the thread ran on a core whose counter
// unit is not the one the events were opened on (an E-core).
func (g *hwGroup) metrics() ([]metric, error) {
	n, err := unix.Read(g.fds[0], g.buf)
	if err != nil {
		return nil, fmt.Errorf("read counters: %w", err)
	}
	words := make([]uint64, n/8) //nolint:mnd // 8-byte words
	for i := range words {
		words[i] = binary.NativeEndian.Uint64(g.buf[8*i:])
	}
	if len(words) != 3+len(g.counters) || words[0] != uint64(len(g.counters)) {
		return nil, fmt.Errorf("read counters: unexpected format (%d words)", len(words))
	}
	enabled, running := words[1], words[2]
	if running < enabled {
		return nil, fmt.Errorf("counters ran %d of %d ns enabled: shared with other events, or the thread ran on "+
			"an E-core (keep CPUS on the P-cores)", running, enabled)
	}
	out := make([]metric, 0, len(g.counters))
	for i, c := range g.counters {
		out = append(out, metric{name: c.name, value: float64(words[3+i])})
	}
	return out, nil
}

func (g *hwGroup) close() error {
	if g == nil {
		return nil
	}
	var errs []error
	for _, fd := range g.fds {
		errs = append(errs, unix.Close(fd))
	}
	return errors.Join(errs...)
}

// cpuCounters are the groups that could be opened (scheduler, then hardware) and why the others could not. A group the
// kernel does not allow is left out and the run goes on without its metrics.
type cpuCounters struct {
	groups  []*hwGroup
	missing []string
}

func openCPUCounters() *cpuCounters {
	c := &cpuCounters{}
	for _, counters := range [][]hwCounter{schedulerCounters(), hardwareCounters()} {
		g, err := openHWGroup(counters)
		if err != nil {
			c.missing = append(c.missing, err.Error())
			continue
		}
		c.groups = append(c.groups, g)
	}
	return c
}

// enable switches the groups on, the hardware group last, right before the clock starts; disable switches them off in
// the reverse order, the hardware group first.
func (c *cpuCounters) enable() error {
	var errs []error
	for _, g := range c.groups {
		errs = append(errs, g.enable())
	}
	return errors.Join(errs...)
}

func (c *cpuCounters) disable() error {
	var errs []error
	for i := len(c.groups) - 1; i >= 0; i-- {
		errs = append(errs, c.groups[i].disable())
	}
	return errors.Join(errs...)
}

func (c *cpuCounters) metrics() ([]metric, error) {
	var out []metric
	for _, g := range c.groups {
		m, err := g.metrics()
		if err != nil {
			return nil, err
		}
		out = append(out, m...)
	}
	return out, nil
}

func (c *cpuCounters) close() error {
	var errs []error
	for _, g := range c.groups {
		errs = append(errs, g.close())
	}
	return errors.Join(errs...)
}
