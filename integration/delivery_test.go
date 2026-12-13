// Reconcile redirect attempts, sender outcomes and physical ClickHouse rows by run and project.

package integration

type accessCounts struct {
	Expected    int `json:"expected"`
	Stored      int `json:"stored"`
	Rejected    int `json:"rejected"`
	Missing     int `json:"missing"`
	Duplicates  int `json:"extra_copies"`
	Unexplained int `json:"unexplained"`
}

func (c accessCounts) Complete() bool {
	return c.Expected > 0 && c.Stored == c.Expected && c.Missing == 0 && c.Rejected == 0 && c.Duplicates == 0 && c.Unexplained == 0
}

func matchAccess(ids map[string]bool, stored map[string]int, outcomes map[string]string) accessCounts {
	c := accessCounts{Expected: len(ids)}
	for id := range ids {
		copies := stored[id]
		if copies == 0 {
			c.Missing++
		} else {
			c.Stored++
			c.Duplicates += copies - 1
		}
		switch outcomes[id] {
		case "rejected":
			c.Rejected++
			if copies != 0 {
				c.Unexplained++
			}
		case "acknowledged":
			if copies == 0 {
				c.Unexplained++
			}
		default:
			c.Unexplained++
		}
	}
	for id := range stored {
		if !ids[id] {
			c.Unexplained++
		}
	}
	for id := range outcomes {
		if !ids[id] {
			c.Unexplained++
		}
	}
	return c
}
