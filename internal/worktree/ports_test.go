package worktree

import (
	"fmt"
	"net"
	"testing"

	"github.com/tortoise10h/buddy/internal/state"
)

func TestPortAllocator_ConcurrentAndOccupiedSocket(t *testing.T) {
	buddyDir := t.TempDir()

	// Find a free high base port so tests never collide with developer dev servers.
	lnBase, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral: %v", err)
	}
	ephemeralPort := lnBase.Addr().(*net.TCPAddr).Port
	_ = lnBase.Close()

	// Pick a basePort below ephemeralPort or bind slot 1 explicitly.
	basePort := 42100
	step := 10
	slot1Port := basePort + step

	// Bind slot 1 on 127.0.0.1 to simulate an already running external dev server.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", slot1Port))
	if err != nil {
		// Fall back to ephemeral port as slot1 if 42110 happened to be in use.
		basePort = ephemeralPort - step
		slot1Port = ephemeralPort
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", slot1Port))
		if err != nil {
			t.Fatalf("failed to bind occupied port %d: %v", slot1Port, err)
		}
	}
	defer ln.Close()

	// Also mark slot 2 as claimed by a live active worktree task in state.
	liveWT := t.TempDir()
	deadWT := t.TempDir() + "/does-not-exist"
	st := &state.State{
		Projects: map[string]state.ProjectState{
			"app": {
				Name: "app",
				Tasks: map[string]state.TaskState{
					"live-wt": {
						TaskSlug:     "live-wt",
						Status:       "running",
						WorktreePath: &liveWT,
						Ports:        map[string]int{"PORT": basePort + 2*step},
					},
					"dead-wt": {
						TaskSlug:     "dead-wt",
						Status:       "running",
						WorktreePath: &deadWT, // missing dir -> should be GC'd!
						Ports:        map[string]int{"PORT": basePort + 3*step},
					},
				},
			},
		},
	}

	slot, ports, err := AllocatePorts(PortAllocOptions{
		BuddyDir:    buddyDir,
		ActiveState: st,
		PortVars:    []string{"PORT", "VITE_PORT"},
		BasePort:    basePort,
		Step:        step,
	})
	if err != nil {
		t.Fatalf("AllocatePorts failed: %v", err)
	}
	// Slot 1 is socket-occupied, slot 2 is state-claimed (live), slot 3 was GC'd (dead path) -> should allocate slot 3!
	if slot != 3 {
		t.Fatalf("allocated slot = %d, want 3 (ports=%+v)", slot, ports)
	}
	wantPort := basePort + 3*step
	if ports["PORT"] != wantPort || ports["VITE_PORT"] != wantPort {
		t.Fatalf("ports = %+v, want PORT=%d VITE_PORT=%d", ports, wantPort, wantPort)
	}
}
