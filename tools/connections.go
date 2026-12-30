package tools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

func matchesAccount(u *store.User, c *ai.ToolConnection) bool {
	return u != nil && u.ID > 0 && !u.IsWorker && c.Service != "" && (c.UserID == 0 || c.UserID == u.ID)
}

func connectionEnabled(scope string, personal bool, decision store.ConnectionState) bool {
	if scope == "" {
		return false
	}
	// Existing team services retain their configured default until a person
	// makes a choice. A personal identity always requires explicit consent.
	if decision.Revision == 0 {
		return !personal
	}
	return decision.Enabled && decision.Definition == scope
}

// Bind a user-specific copy. The catalog and already-bound turn snapshots
// are immutable. Reading the actor's settings is unnecessary for built-ins.
func bindConnectionAccess(ctx context.Context, s *store.Store, u *store.User, ts []ai.Tool) []ai.Tool {
	if !slices.ContainsFunc(ts, func(t ai.Tool) bool { return t.Connection != nil }) {
		return ts
	}
	var decisions map[string]store.ConnectionState
	if s != nil && u != nil && u.ID > 0 && !u.IsWorker {
		state, err := s.ConnectionStates(ctx, u.ID)
		if err == nil {
			decisions = state
		}
	}
	out := make([]ai.Tool, 0, len(ts))
	for _, t := range ts {
		if c := t.Connection; c != nil {
			state := decisions[c.Service]
			if decisions == nil || !matchesAccount(u, c) || !connectionEnabled(c.Scope, c.UserID != 0, state) ||
				t.ConnectionRevision != 0 && t.ConnectionRevision != state.Revision {
				continue
			}
			if state.Revision != 0 && t.ConnectionRevision == 0 {
				t.ApprovalBinding += fmt.Sprintf("/connection/%s/%d", c.Scope, state.Revision)
				t.ConnectionRevision = state.Revision
			}
		}
		out = append(out, t)
	}
	return out
}

func connectionStillAllowed(ctx context.Context, s *store.Store, u *store.User, t ai.Tool) bool {
	if !matchesAccount(u, t.Connection) {
		return false
	}
	states, err := s.ConnectionStates(ctx, u.ID)
	d := states[t.Connection.Service]
	return err == nil && d.Revision == t.ConnectionRevision && connectionEnabled(t.Connection.Scope, t.Connection.UserID != 0, d)
}

type ConnectionOperation struct {
	Name     string `json:"name"`
	Effect   string `json:"effect"`
	Approval bool   `json:"approval"`
	Group    bool   `json:"group"`
}
type ConnectionView struct {
	Name          string                `json:"name"`
	Account       string                `json:"account"`
	Access        string                `json:"access"`
	Required      string                `json:"required"`
	Personal      bool                  `json:"personal"`
	Available     bool                  `json:"available"`
	Enabled       bool                  `json:"enabled"`
	CanDisconnect bool                  `json:"can_disconnect"`
	Revision      int64                 `json:"revision"`
	Preview       string                `json:"preview"`
	Operations    []ConnectionOperation `json:"operations"`
	scope         string
}

// A stale page must be refreshed after a catalog change or service restart.
// The internal provider fingerprint, which includes headers, stays server-side.
var catalogGeneration = rand.Text()

func ConnectionViews(ctx context.Context, d Deps, u *store.User) ([]ConnectionView, error) {
	if u == nil || u.IsWorker || u.ID <= 0 || u.Status != store.UserActive || d.Store == nil {
		return nil, store.ErrForbidden
	}
	var grants []store.Grant
	if !u.IsSuperadmin {
		var err error
		if grants, err = d.Store.PermsOf(ctx, u.ID); err != nil {
			return nil, err
		}
	}
	decisions, err := d.Store.ConnectionStates(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	views := map[string]*ConnectionView{}
	add := func(c *ai.ToolConnection) *ConnectionView {
		if !matchesAccount(u, c) {
			return nil
		}
		if !u.IsSuperadmin && (c.RequiredAction == reqSuper || !hasAnyActive(grants, c.RequiredAction)) {
			return nil
		}
		view := views[c.Service]
		if view == nil {
			view = &ConnectionView{Name: c.Service, Account: c.Label, Access: c.Access, Personal: c.UserID != 0, Required: c.RequiredAction}
			views[c.Service] = view
		}
		return view
	}
	for _, c := range d.Accounts {
		add(&c)
	}
	for _, t := range d.withExtensions(nil) {
		if t.Connection == nil {
			continue
		}
		c := t.Connection
		v := add(c)
		if v == nil || c.Scope == "" {
			continue
		}
		if v.scope != "" && v.scope != c.Scope {
			return nil, store.ErrConflict
		}
		v.scope = c.Scope
		v.Available = true
		v.Operations = append(v.Operations, ConnectionOperation{Name: t.Name, Effect: t.Effect, Approval: t.ApprovalRequired, Group: !t.GroupSensitive})
	}
	// Allow withdrawing a prior consent even after loss of a grant or
	// removal from the catalog. Do not expose the replacement identity.
	for name, decision := range decisions {
		if decision.Enabled && views[name] == nil {
			views[name] = &ConnectionView{Name: name}
		}
	}
	out := make([]ConnectionView, 0, len(views))
	for name, v := range views {
		prior := decisions[name]
		v.Revision = prior.Revision
		v.Enabled = connectionEnabled(v.scope, v.Personal, prior)
		v.CanDisconnect = prior.Enabled || prior.Revision == 0 && !v.Personal
		if v.Available {
			v.Preview = fmt.Sprintf("%x", sha256.Sum256([]byte(catalogGeneration+v.scope)))
		}
		slices.SortFunc(v.Operations, func(a, b ConnectionOperation) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, *v)
	}
	slices.SortFunc(out, func(a, b ConnectionView) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func DecideConnection(ctx context.Context, d Deps, u *store.User, service string, revision int64, enable bool, preview string) error {
	views, err := ConnectionViews(ctx, d, u)
	if err != nil {
		return err
	}
	for _, v := range views {
		if service != v.Name {
			continue
		}
		if revision != v.Revision || enable && (v.Enabled || !v.Available || v.Preview != preview) || !enable && !v.CanDisconnect {
			return store.ErrConflict
		}
		return d.Store.DecideConnection(ctx, u.ID, service, revision, enable, v.scope)
	}
	return store.ErrForbidden
}
