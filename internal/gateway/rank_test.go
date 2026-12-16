package gateway

import (
	"slices"
	"testing"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

func TestRank(t *testing.T) {
	st := func(cost, ok int64) store.Stat { return store.Stat{CostMicros: cost, OK: ok} }
	cases := []struct {
		name  string
		in    []string
		stats map[string]store.Stat
		want  []string
	}{
		{"none ranked", []string{"a", "b"}, map[string]store.Stat{"a": st(900, 5), "b": st(1, 5)}, []string{"a", "b"}},
		{"all ranked", []string{"a", "b", "c"},
			map[string]store.Stat{"a": st(3000, 30), "b": st(1000, 30), "c": st(2000, 30)}, []string{"b", "c", "a"}},
		{"unranked keeps position", []string{"a", "x", "c"},
			map[string]store.Stat{"a": st(3000, 30), "x": st(1, 1), "c": st(1000, 30)}, []string{"c", "x", "a"}},
		{"tie keeps configured order", []string{"a", "b"},
			map[string]store.Stat{"a": st(1000, 20), "b": st(2000, 40)}, []string{"a", "b"}},
		{"19 is not ranked", []string{"a", "b"},
			map[string]store.Stat{"a": st(9000, 20), "b": st(1, 19)}, []string{"a", "b"}},
		{"20 is ranked", []string{"a", "b", "c"},
			map[string]store.Stat{"a": st(9000, 20), "c": st(1, 20)}, []string{"c", "b", "a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := slices.Clone(c.in)
			got := rank(in, c.stats, MinOK)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
			if !slices.Equal(in, c.in) {
				t.Fatalf("input modified: %v", in)
			}
		})
	}
}
