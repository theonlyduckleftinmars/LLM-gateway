package gateway

import (
	"slices"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

// MinOK is the accepted answers a target needs before its cost per answer is trusted.
const MinOK = 20

// rank returns targets with the ranked ones (OK >= minOK) refilled into their own
// positions, cheapest cost per accepted answer first; unranked targets keep theirs.
// shortcut: a target that rarely gets traffic never reaches MinOK, so it keeps its configured place; send it a small share of traffic once there are two real providers.
func rank(targets []string, stats map[string]store.Stat, minOK int64) []string {
	out := slices.Clone(targets)
	var pos []int
	var ranked []string
	for i, t := range targets {
		if stats[t].OK >= minOK {
			pos = append(pos, i)
			ranked = append(ranked, t)
		}
	}
	slices.SortStableFunc(ranked, func(a, b string) int {
		x, y := stats[a].CostMicros*stats[b].OK, stats[b].CostMicros*stats[a].OK
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	})
	for i, p := range pos {
		out[p] = ranked[i]
	}
	return out
}
