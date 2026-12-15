package server

import (
	"log"

	"github.com/Autumn-27/artex/db"
)

// IntentLineage is the per-intent ancestry summary the UI uses to make
// continuation chains visible in the Workers list. Edges are the single source
// of truth (intent --yields--> fact, fact --derived_from--> intent):
//
//	FromIntents: upstream intents this intent continues, i.e. intents that
//	             yielded the facts it was derived from (or a direct
//	             intent --derived_from/spawns--> intent link).
//	Parents:     upstream node ids this intent was derived from.
//	Yields:      downstream node ids this intent produced (facts/findings).
type IntentLineage struct {
	FromIntents []int64
	Parents     []int64
	Yields      []int64
}

func appendUniqueInt64(s []int64, v int64) []int64 {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// intentLineageFor builds lineage for the given intent ids from one exploration
// store. Two edge hops are needed: the derived_from facts may have been yielded
// by intents that are not themselves in the page.
func intentLineageFor(store *db.ExplorationStore, ids []int64) (map[int64]IntentLineage, error) {
	out := make(map[int64]IntentLineage, len(ids))
	if len(ids) == 0 || store == nil {
		return out, nil
	}
	idSet := make(map[int64]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	edges, err := store.EdgesTouching(ids)
	if err != nil {
		return nil, err
	}
	// fact/finding id -> intents in this page derived from it.
	derivedBy := make(map[int64][]int64)
	var parentIDs []int64
	parentSeen := make(map[int64]bool)
	for _, e := range edges {
		if idSet[e.From] && e.Rel == db.RelYields {
			l := out[e.From]
			l.Yields = appendUniqueInt64(l.Yields, e.To)
			out[e.From] = l
		}
		if idSet[e.To] && (e.Rel == db.RelDerivedFrom || e.Rel == db.RelSpawns) {
			l := out[e.To]
			l.Parents = appendUniqueInt64(l.Parents, e.From)
			if idSet[e.From] {
				l.FromIntents = appendUniqueInt64(l.FromIntents, e.From)
			} else {
				derivedBy[e.From] = appendUniqueInt64(derivedBy[e.From], e.To)
				if !parentSeen[e.From] {
					parentSeen[e.From] = true
					parentIDs = append(parentIDs, e.From)
				}
			}
			out[e.To] = l
		}
	}
	if len(parentIDs) == 0 {
		return out, nil
	}
	// Resolve which upstream intent yielded each parent fact/finding.
	pedges, err := store.EdgesTouching(parentIDs)
	if err != nil {
		return nil, err
	}
	for _, e := range pedges {
		if e.Rel != db.RelYields {
			continue
		}
		children := derivedBy[e.To]
		if len(children) == 0 {
			continue
		}
		for _, cid := range children {
			l := out[cid]
			l.FromIntents = appendUniqueInt64(l.FromIntents, e.From)
			out[cid] = l
		}
	}
	return out, nil
}

// attachIntentLineage fills the lineage fields on dtos from in (same order).
func attachIntentLineage(store *db.ExplorationStore, in []*db.Node, dtos []TaskNodeDTO) {
	if len(in) == 0 || len(dtos) == 0 {
		return
	}
	ids := make([]int64, 0, len(in))
	for _, n := range in {
		ids = append(ids, n.ID)
	}
	lin, err := intentLineageFor(store, ids)
	if err != nil {
		log.Printf("[intents] lineage ids=%d: %v", len(ids), err)
		return
	}
	for i, n := range in {
		if i >= len(dtos) {
			break
		}
		l := lin[n.ID]
		dtos[i].Parents = i64ss(l.Parents)
		dtos[i].FromIntents = i64ss(l.FromIntents)
		dtos[i].Yields = i64ss(l.Yields)
	}
}

func i64ss(in []int64) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, i64s(v))
	}
	return out
}
