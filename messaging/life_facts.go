package messaging

import "sort"

// lifeFact is the P0 contract for all v2 modules. Modules write facts, never
// dialogue; the snapshot arbiter picks at most a couple of them per turn.
type lifeFact struct {
	Kind         string
	Text         string
	Priority     int
	Physical     bool // hard facts: illness, shift, wallet band; never suppressed
	Suppressible bool // emotional drama only; may be dropped when user comforts
}

// selectLifeFacts applies the v2 arbitration rules:
//   - suppressible drama is dropped when suppressNegative is true;
//   - physical facts are never dropped, even if Suppressible was set by mistake;
//   - higher priority wins, stable order breaks ties;
//   - limit defaults to 2 and is capped at 2.
func selectLifeFacts(facts []lifeFact, suppressNegative bool, limit int) []lifeFact {
	if limit <= 0 || limit > 2 {
		limit = 2
	}
	candidates := make([]lifeFact, 0, len(facts))
	for _, fact := range facts {
		if suppressNegative && fact.Suppressible && !fact.Physical {
			continue
		}
		if fact.Text == "" {
			continue
		}
		candidates = append(candidates, fact)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Priority > candidates[j].Priority
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates
}

// lifeFactsWithFallback guarantees a non-empty Z line when the life module is
// enabled but every candidate was suppressed or missing.
func lifeFactsWithFallback(facts []lifeFact, suppressNegative bool, limit int, fallback lifeFact) []lifeFact {
	selected := selectLifeFacts(facts, suppressNegative, limit)
	if len(selected) > 0 {
		return selected
	}
	if fallback.Text == "" {
		return nil
	}
	fallback.Physical = true
	fallback.Suppressible = false
	return []lifeFact{fallback}
}
