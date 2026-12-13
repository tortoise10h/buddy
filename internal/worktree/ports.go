package worktree

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/tortoise10h/buddy/internal/state"
)

// PortAllocOptions configures race-free dev-server port allocation.
type PortAllocOptions struct {
	BuddyDir    string
	ActiveState *state.State
	PortVars    []string // e.g. ["PORT", "VITE_PORT"]
	BasePort    int      // default 3000 (slot 1 -> 3010)
	Step        int      // default 10
	MaxSlots    int      // default 100
}

// AllocatePorts claims the lowest free, live-bindable port slot under an advisory flock,
// scanning active worktree tasks in ActiveState and GC'ing dead/closed slots.
func AllocatePorts(opts PortAllocOptions) (slot int, ports map[string]int, err error) {
	base := opts.BasePort
	if base <= 0 {
		base = 3000
	}
	step := opts.Step
	if step <= 0 {
		step = 10
	}
	maxSlots := opts.MaxSlots
	if maxSlots <= 0 {
		maxSlots = 100
	}
	vars := opts.PortVars
	if len(vars) == 0 {
		vars = []string{"PORT", "VITE_PORT"}
	}

	buddyDir := strings.TrimSpace(opts.BuddyDir)
	if buddyDir == "" {
		buddyDir = state.GetBuddyDir()
	}
	lockPath := filepath.Join(buddyDir, "state", ".ports.lock")

	err = state.WithLockFile(lockPath, func() error {
		occupiedPorts := collectOccupiedPorts(opts.ActiveState)

		for s := 1; s <= maxSlots; s++ {
			cand := base + (s * step)
			if occupiedPorts[cand] {
				continue
			}
			if !isTCPPortBindable(cand) {
				continue
			}
			slot = s
			ports = make(map[string]int, len(vars))
			for _, v := range vars {
				name := strings.TrimSpace(v)
				if name != "" {
					ports[name] = cand
				}
			}
			return nil
		}
		return fmt.Errorf("no free bindable dev port found starting at %d (step %d, checked %d slots)", base+step, step, maxSlots)
	})
	return slot, ports, err
}

func collectOccupiedPorts(st *state.State) map[int]bool {
	used := make(map[int]bool)
	if st == nil {
		return used
	}
	for _, p := range st.Projects {
		for _, t := range p.Tasks {
			if !isLiveOpenStatus(t.Status) {
				continue
			}
			// Garbage-collect slots whose worktree directory no longer exists.
			if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
				if _, err := os.Stat(*t.WorktreePath); os.IsNotExist(err) {
					continue
				}
			}
			for _, port := range t.Ports {
				if port > 0 {
					used[port] = true
				}
			}
		}
	}
	return used
}

func isTCPPortBindable(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
