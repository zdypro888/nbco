package ledger

import (
	"fmt"
	"slices"
	"strings"
)

type Policy struct {
	ID          int64           `json:"id"`
	Category    string          `json:"category"`
	Body        string          `json:"body"`
	RequireNote bool            `json:"require_note"`
	Status      string          `json:"status"`
	Proposer    string          `json:"proposer,omitempty"`
	Settings    *ReviewSettings `json:"settings,omitempty"`
}

func (p Policy) Applies(category string) bool {
	return p.Status == "active" && (p.Category == "" || MatchKey(p.Category) == MatchKey(category))
}

func (p Policy) Check() Check {
	return Check{Kind: "policy", Question: fmt.Sprintf("按费用制度 #%d 核对并补充说明。%s", p.ID, p.Body)}
}

type PolicySuggestion struct {
	Item     string          `json:"item"`
	Category string          `json:"category"`
	Count    int             `json:"count"`
	Repeated int             `json:"repeated"`
	Examples []PolicyExample `json:"examples"`
}
type PolicyExample struct {
	ID    int64  `json:"id"`
	Month string `json:"month"`
}

// Team-only review prompts. Never turn explanations or document text into a
// rule, and never fold unlike packs, units or currencies into one example.
func policySuggestions(months [3]string, history []Entry) []PolicySuggestion {
	type key struct {
		item     comparableItem
		category string
	}
	type group struct {
		PolicySuggestion
		notes   map[string]int
		current bool
	}
	groups := map[key]*group{}
	var ordered []*group
	for _, e := range history {
		if e.Status != Posted || e.RefundOf > 0 || len(e.Items) != 1 || strings.TrimSpace(e.Explanation) == "" || len(e.Date) < 7 {
			continue
		}
		if !slices.Contains(months[:], e.Date[:7]) || !slices.ContainsFunc(e.Checks, func(c Check) bool { return c.Kind == "quantity" || c.Kind == "context" || c.Kind == "price" }) {
			continue
		}
		obs := observations{}
		obs.add(e.Draft, 0, nil)
		for k, o := range obs {
			key := key{k, e.Category}
			g := groups[key]
			if g == nil {
				g = &group{PolicySuggestion: PolicySuggestion{Item: o.label() + " · " + o.Currency + "/" + o.Unit, Category: e.Category}, notes: map[string]int{}}
				groups[key] = g
				ordered = append(ordered, g)
			}
			g.Count++
			if e.Date[:7] == months[2] {
				g.current = true
			}
			if len(g.Examples) < 5 {
				g.Examples = append(g.Examples, PolicyExample{e.ID, e.Date[:7]})
			}
			note := MatchKey(e.Explanation)
			if note != "" {
				g.notes[note]++
				g.Repeated = max(g.Repeated, g.notes[note])
			}
		}
	}
	var out []PolicySuggestion
	for _, g := range ordered {
		if g.Count >= 2 && g.current {
			out = append(out, g.PolicySuggestion)
		}
	}
	slices.SortStableFunc(out, func(a, b PolicySuggestion) int { return b.Count - a.Count })
	return out[:min(12, len(out))]
}

type ExpenseAlias struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Canonical string `json:"canonical"`
	Spec      string `json:"spec"`
	Unit      string `json:"unit"`
	Currency  string `json:"currency"`
}
