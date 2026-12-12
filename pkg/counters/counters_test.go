package counters

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sample(at time.Time, rx, errs uint64) Sample {
	return Sample{At: at, Values: map[string]uint64{"rx_bytes": rx, "rx_errors": errs}}
}

func TestPeakAndRate(t *testing.T) {
	tr := NewTracker(time.Minute)
	t0 := time.Unix(1000, 0)
	tr.Add(sample(t0, 0, 0))
	tr.Add(sample(t0.Add(10*time.Second), 25_000_000, 0)) // 20 Mbit/s
	tr.Add(sample(t0.Add(20*time.Second), 26_250_000, 0)) // 1 Mbit/s
	if tr.Rate() != 1e6 || tr.Peak() != 20e6 {
		t.Fatalf("rate %v peak %v", tr.Rate(), tr.Peak())
	}
	tr.Reset()
	if tr.Peak() != 0 {
		t.Fatal("peak survived a reset")
	}
}

func TestPeakSkipsIntervalsOfOurOwnProbe(t *testing.T) {
	tr := NewTracker(time.Minute)
	t0 := time.Unix(1000, 0)
	tr.Add(sample(t0, 0, 0))
	tr.Exclude(t0.Add(13 * time.Second))
	tr.Add(sample(t0.Add(10*time.Second), 25_000_000, 0))
	tr.Add(sample(t0.Add(20*time.Second), 50_000_000, 0))
	if tr.Peak() != 0 {
		t.Fatalf("the probe counted as traffic: peak %v", tr.Peak())
	}
	tr.Add(sample(t0.Add(30*time.Second), 75_000_000, 0))
	if tr.Peak() != 20e6 {
		t.Fatalf("peak %v", tr.Peak())
	}
}

func TestErrorGrowthWithinTheWindow(t *testing.T) {
	tr := NewTracker(time.Minute)
	t0 := time.Unix(1000, 0)
	tr.Add(sample(t0, 0, 100))
	tr.Add(sample(t0.Add(30*time.Second), 0, 105))
	if g := tr.ErrorGrowth(); g != 5 {
		t.Fatalf("growth %d", g)
	}
	tr.Add(sample(t0.Add(90*time.Second), 0, 107))
	if g := tr.ErrorGrowth(); g != 2 {
		t.Fatalf("growth after the window moved %d", g)
	}
	tr.Add(sample(t0.Add(100*time.Second), 0, 3)) // the interface was recreated
	if g := tr.ErrorGrowth(); g != 3 {
		t.Fatalf("growth after a reset %d", g)
	}
}

func TestRead(t *testing.T) {
	Root = t.TempDir()
	dir := filepath.Join(Root, "wg0", "statistics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "rx_bytes"), []byte("12345\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "tx_carrier_errors"), []byte("2\n"), 0o644)

	s, ok := Read("wg0", time.Now())
	if !ok || s.Values["rx_bytes"] != 12345 || s.Values["tx_carrier_errors"] != 2 {
		t.Fatalf("sample %+v %v", s, ok)
	}
	if _, ok := Read("missing", time.Now()); ok {
		t.Fatal("a missing interface was read")
	}
}
