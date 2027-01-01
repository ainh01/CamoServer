package phase3

import (
	"slices"
	"testing"
)

func TestSplitRunnerProxiesEvenly(t *testing.T) {
	proxies := []string{"p1", "p2", "p3", "p4", "p5"}
	parts := SplitRunnerProxies(proxies, 2)
	if len(parts) != 2 || len(parts[0]) != 3 || len(parts[1]) != 2 {
		t.Fatalf("split lengths = %v", []int{len(parts[0]), len(parts[1])})
	}
	got := append(append([]string{}, parts[0]...), parts[1]...)
	slices.Sort(got)
	want := append([]string{}, proxies...)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("split proxies = %v, want %v", got, want)
	}
}

func TestSplitRunnerProxiesMoreRunnersThanProxies(t *testing.T) {
	parts := SplitRunnerProxies([]string{"p1", "p2"}, 4)
	if len(parts) != 4 || len(parts[0]) != 1 || len(parts[1]) != 1 || len(parts[2]) != 0 || len(parts[3]) != 0 {
		t.Fatalf("split lengths = %d,%d,%d,%d", len(parts[0]), len(parts[1]), len(parts[2]), len(parts[3]))
	}
	got := append(append([]string{}, parts[0]...), parts[1]...)
	slices.Sort(got)
	if !slices.Equal(got, []string{"p1", "p2"}) {
		t.Fatalf("split proxies = %v", got)
	}
}
