package tools

import (
	"context"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

type TaskOption struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Worker bool   `json:"worker,omitempty"`
}

type TaskOptions struct {
	Projects []TaskOption `json:"projects"`
	People   []TaskOption `json:"people"`
}

func mayAssignTo(assigner, person *store.User, grants []store.Grant) bool {
	if person.Status != store.UserActive {
		return false
	}
	if person.IsWorker && person.IsSuperadmin && !assigner.IsSuperadmin &&
		(person.OwnerID == nil || *person.OwnerID != assigner.ID) {
		return false
	}
	return assigner.IsSuperadmin || person.ID == assigner.ID || perm.CheckActive(grants, perm.ActCreateProject, person.ID)
}

// AssignmentOptions is a display projection of assign_task. It does not
// authorize future writes, which go through the normal tool checks again.
func AssignmentOptions(ctx context.Context, db *store.Store, u *store.User) (*TaskOptions, error) {
	var grants []store.Grant
	var projects []store.Project
	var err error
	if u.IsSuperadmin {
		projects, err = db.ListProjects(ctx)
	} else {
		grants, err = db.PermsOf(ctx, u.ID)
		if err != nil {
			return nil, err
		}
		if len(filterByPerm([]ai.Tool{{Name: "assign_task"}}, u, grants)) == 0 {
			return nil, store.ErrForbidden
		}
		projects, err = db.ProjectsByCreator(ctx, u.ID)
	}
	if err != nil {
		return nil, err
	}
	people, err := db.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := &TaskOptions{Projects: []TaskOption{}, People: []TaskOption{}}
	for _, project := range projects {
		if project.Status == store.ProjectActive {
			out.Projects = append(out.Projects, TaskOption{ID: project.ID, Name: project.Name})
		}
	}
	for _, person := range people {
		if mayAssignTo(u, person, grants) {
			out.People = append(out.People, TaskOption{ID: person.ID, Name: person.Name, Worker: person.IsWorker})
		}
	}
	return out, nil
}
