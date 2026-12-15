package duomu

import (
	"context"
	"net/http"
	"net/url"
	"slices"
)

type codexPaneBinding struct {
	Name    string `json:"name"`
	Session string `json:"session"`
}

func (b codexPaneBinding) forWorker(name string) string {
	if b.Name == name {
		return b.Session
	}
	return ""
}

func (s *Server) codexPaneSession(a Agent) string {
	if id := workerAgentSession(a); id != "" {
		return id
	}
	return s.codexIDByTitle(a.TerminalTitle, deref(a.Cwd))
}

const nodeCodexSessionsPath = "/api/codex/sessions"

func (s *Server) nodeCodexSessions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.localCodexSessions(r.Context(), r.URL.Query()["pane"]))
}

func (s *Server) localCodexSessions(ctx context.Context, panes []string) map[string]codexPaneBinding {
	bindings := map[string]codexPaneBinding{}
	agents, _, err := s.herdr.AgentsListed(ctx, "")
	if err != nil {
		return bindings
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			break
		}
		if name := deref(a.Name); name != "" && deref(a.Agent) == "codex" && slices.Contains(panes, a.PaneID) {
			if id := s.codexPaneSession(a); id != "" {
				bindings[a.PaneID] = codexPaneBinding{Name: name, Session: id}
			}
		}
	}
	return bindings
}

func (s *Server) codexSessions(ctx context.Context, machine string, panes []string) map[string]codexPaneBinding {
	if machine == "" {
		return s.localCodexSessions(ctx, panes)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return nil
	}
	var bindings map[string]codexPaneBinding
	q := url.Values{"pane": panes}
	if err := nodeJSON(ctx, client, "GET", nodeCodexSessionsPath+"?"+q.Encode(), nil, &bindings); err != nil {
		return nil
	}
	return bindings
}
