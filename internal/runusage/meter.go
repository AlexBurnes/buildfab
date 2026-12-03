package runusage

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	linuxOS  = "linux"
	noSample = "—"
)

// Meter tracks only workloads launched with its context.
type Meter struct {
	mu         sync.Mutex
	running    map[*workload]bool
	generation uint64
	display    string
}
type workload struct {
	pid          int
	engine, name string
}
type contextKey struct{}

// WithMeter enables resource tracking for a single invocation.
func WithMeter(ctx context.Context) (context.Context, *Meter) {
	m := &Meter{running: make(map[*workload]bool)}
	return context.WithValue(ctx, contextKey{}, m), m
}

func (m *Meter) track(w *workload) func() {
	m.mu.Lock()
	m.running[w] = true
	m.generation++
	m.display = ""
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.running, w)
		m.generation++
		m.display = ""
	}
}

// TrackProcess registers a shell until the returned function is called.
func TrackProcess(ctx context.Context, pid int) func() {
	if m, ok := ctx.Value(contextKey{}).(*Meter); ok {
		return m.track(&workload{pid: pid})
	}
	return func() {}
}

// Run samples buffered commands as well as streamed commands.
func Run(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	defer TrackProcess(ctx, cmd.Process.Pid)()
	return cmd.Wait()
}

// Container assigns a unique engine name so stats cannot include unrelated containers.
func Container(ctx context.Context, engine string, args []string) ([]string, func()) {
	m, ok := ctx.Value(contextKey{}).(*Meter)
	if !ok {
		return args, func() {}
	}
	name := "buildfab-" + strings.ToLower(rand.Text())
	return append(args, "--name", name), m.track(&workload{engine: engine, name: name})
}

// Display reports the latest sample for the currently registered workloads.
func (m *Meter) Display() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.display == "" {
		return noSample
	}
	return m.display
}

// Poll samples local process trees and batches container requests by engine.
func (m *Meter) Poll(ctx context.Context) {
	for ctx.Err() == nil {
		m.sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (m *Meter) sample(ctx context.Context) {
	m.mu.Lock()
	version := m.generation
	roots := make(map[int]bool)
	containers := make(map[string][]string)
	for w := range m.running {
		if w.pid != 0 {
			roots[w.pid] = true
		} else {
			containers[w.engine] = append(containers[w.engine], w.name)
		}
	}
	m.mu.Unlock()

	total, measured := processMemory(roots)
	count := len(roots)
	for engine, names := range containers {
		count += len(names)
		sub, cancel := context.WithTimeout(ctx, 3*time.Second)
		args := append([]string{"stats", "--no-stream", "--format", "{{.MemUsage}}"}, names...)
		out, err := exec.CommandContext(sub, engine, args...).Output()
		cancel()
		if err != nil && len(out) == 0 {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if n, ok := memoryBytes(strings.SplitN(line, "/", 2)[0]); ok {
				total += n
				measured++
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != version {
		return
	}
	if measured == 0 {
		m.display = ""
		return
	}
	m.display = fmt.Sprintf("%.1f MiB", float64(total)/(1<<20))
	if measured < count {
		m.display += " (partial)"
	}
}

func memoryBytes(input string) (uint64, bool) {
	s := strings.TrimSpace(input)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i < 1 {
		return 0, false
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	units := map[string]float64{"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "KIB": 1 << 10, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40}
	unit, ok := units[strings.ToUpper(strings.TrimSpace(s[i:]))]
	return uint64(n * unit), err == nil && ok
}

// Read each Linux process once. Parent and child may share resident pages.
func processMemory(roots map[int]bool) (bytes uint64, measured int) {
	if len(roots) == 0 || runtime.GOOS != linuxOS {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return
	}
	children := make(map[int][]int)
	pages := make(map[int]uint64)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// comm can contain spaces and closing parentheses. Field 3 starts after the last ')'.
		s := string(data)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) < 22 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		rss, err := strconv.ParseUint(fields[21], 10, 64)
		if err != nil {
			continue
		}
		children[ppid] = append(children[ppid], pid)
		pages[pid] = rss
	}
	var stack []int
	for pid := range roots {
		if _, ok := pages[pid]; ok {
			measured++
			stack = append(stack, pid)
		}
	}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		rss, ok := pages[pid]
		if !ok {
			continue
		}
		bytes += rss * uint64(pageSize)
		delete(pages, pid)
		stack = append(stack, children[pid]...)
	}
	return
}
