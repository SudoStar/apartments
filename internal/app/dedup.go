package app

import (
	"math"
	"sort"

	"apartments/internal/domain"
)

// sameProperty reports whether two listings from different portals very
// likely describe the same apartment.
func sameProperty(a, b *domain.Listing) bool {
	if a.Source == b.Source || a.District == 0 || a.District != b.District {
		return false
	}
	if a.Price <= 0 || b.Price <= 0 || a.Area <= 0 || b.Area <= 0 {
		return false
	}
	if a.Rooms > 0 && b.Rooms > 0 && a.Rooms != b.Rooms {
		return false
	}
	areaTol, priceTol := 1.0, 0.02
	if a.Project || b.Project {
		// Project units come in many near-identical variants; be strict.
		areaTol, priceTol = 0.5, 0
	}
	if math.Abs(a.Area-b.Area) > areaTol {
		return false
	}
	return math.Abs(a.Price-b.Price) <= priceTol*math.Max(a.Price, b.Price)
}

// findDuplicates groups cross-portal duplicates. It returns listing ID →
// group ID (the smallest member ID) for listings that have a duplicate.
func findDuplicates(ls []*domain.Listing) map[int64]int64 {
	byDistrict := map[int][]*domain.Listing{}
	for _, l := range ls {
		if l.District != 0 {
			byDistrict[l.District] = append(byDistrict[l.District], l)
		}
	}
	parent := map[int64]int64{}
	var find func(int64) int64
	find = func(x int64) int64 {
		p, ok := parent[x]
		if !ok || p == x {
			return x
		}
		r := find(p)
		parent[x] = r
		return r
	}
	union := func(a, b int64) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra > rb {
			ra, rb = rb, ra
		}
		parent[ra] = ra
		parent[rb] = ra
	}
	for _, group := range byDistrict {
		// Sort by price so only nearby candidates need comparing.
		sort.Slice(group, func(i, j int) bool { return group[i].Price < group[j].Price })
		for i, a := range group {
			for _, b := range group[i+1:] {
				if b.Price > a.Price*1.021 {
					break
				}
				if sameProperty(a, b) {
					union(a.ID, b.ID)
				}
			}
		}
	}
	// Only union() adds entries to parent, so every key is in a group of ≥2.
	out := make(map[int64]int64, len(parent))
	for id := range parent {
		out[id] = find(id)
	}
	return out
}
