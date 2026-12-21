package duomu

import (
	"context"
	"net/http"
)

// Older nodes do not recognize this route. Project lookups must never fall
// through to the separate PR discovery endpoint on those nodes.
const nodeTaskProjectsPath = "/api/task-projects"

type taskProjectsRequest struct {
	Cwd     string          `json:"cwd"`
	Session string          `json:"session,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Machine string          `json:"machine,omitempty"`
	Cursor  *deliveryCursor `json:"cursor,omitempty"`
}

func (s *Server) readTaskProjects(ctx context.Context, req taskProjectsRequest) []taskProject {
	if req.Session != "" {
		return s.taskEditProjects(ctx, taskDeliveryRequest{
			Cwd: req.Cwd, Session: req.Session, Kind: req.Kind, Cursor: req.Cursor,
		}, req.Machine)
	}
	if project := resolveTaskProject(ctx, req.Cwd, s.home, req.Machine, false); project != nil {
		return []taskProject{*project}
	}
	return nil
}

func (s *Server) nodeTaskProjects(w http.ResponseWriter, r *http.Request) {
	var req taskProjectsRequest
	if decode(w, r, &req) {
		writeJSON(w, http.StatusOK, s.readTaskProjects(r.Context(), req))
	}
}

func (s *Server) taskProjectsOn(ctx context.Context, machine string, req taskProjectsRequest) ([]taskProject, error) {
	req.Machine = machine
	if machine == "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		projects := s.readTaskProjects(ctx, req)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return projects, nil
	}
	var projects []taskProject
	client, err := s.herdr.Client(machine)
	if err == nil {
		err = nodeJSON(ctx, client, http.MethodPost, nodeTaskProjectsPath, req, &projects)
	}
	return projects, err
}
