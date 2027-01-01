package engine

// SessionTarget contains the identity fields shared by desktop and gateway.
type SessionTarget struct {
	Key, Machine, Engine, NativeID, ManagedID string
	Remote                                    bool
}

// ResolveSessionLink prefers qualified keys, then the source host. A tie
// must never open a different session depending on the order of the list.
func ResolveSessionLink[T any](origin SessionTarget, d SessionLink, rows []T, target func(T) SessionTarget) (int, bool) {
	index := -1
	if d.ID == "" {
		return index, false
	}
	var key string
	best := 0
	for i, row := range rows {
		s := target(row)
		if s.Key == "" {
			continue
		}
		if d.Engine != "" && d.Engine != s.Engine || d.Machine != "" && d.Machine != s.Machine {
			continue
		}
		score := 0
		switch {
		case d.ID == s.Key || s.NativeID != "" && d.ID == s.Machine+":"+s.Engine+":"+s.NativeID:
			score = 3
		case d.ID == s.NativeID || d.ID == s.ManagedID || s.NativeID != "" && d.ID == s.Engine+":"+s.NativeID:
			score = 1
			if origin.Machine != "" && s.Machine == origin.Machine || origin.Machine == "" && !origin.Remote && !s.Remote {
				score = 2
			}
		default:
			continue
		}
		if score > best {
			index, key, best = i, s.Key, score
		} else if score == best && key != s.Key {
			key = ""
		}
	}
	return index, key != ""
}
