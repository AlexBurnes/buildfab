package runusage

import (
	"context"
	"os"
	"runtime"
	"testing"
)

func TestWorkloadLifetime(t *testing.T) {
	args := []string{"run", "--rm"}
	plain, release := Container(context.Background(), "docker", args)
	release()
	if len(plain) != len(args) {
		t.Fatal(plain)
	}
	ctx, m := WithMeter(context.Background())
	first, done := Container(ctx, "docker", args)
	second, done2 := Container(ctx, "podman", args)
	if len(first) != 4 || first[2] != "--name" || first[3] == second[3] {
		t.Fatal(first, second)
	}
	done()
	done2()
	stop := TrackProcess(ctx, os.Getpid())
	m.sample(ctx)
	if runtime.GOOS == linuxOS && m.Display() == noSample {
		t.Fatal("missing process RSS")
	}
	stop()
	if m.Display() != noSample {
		t.Fatal("stale sample")
	}
}
func TestEngineMemoryUnits(t *testing.T) {
	for s, want := range map[string]uint64{"5.5MiB": 5767168, "1.2 MB": 1200000, "42B": 42} {
		if n, ok := memoryBytes(s); !ok || n != want {
			t.Fatal(s, n, ok)
		}
	}
	if _, ok := memoryBytes("--"); ok {
		t.Fatal("unavailable stats")
	}
}
