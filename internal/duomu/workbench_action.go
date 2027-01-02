package duomu

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"log"
	"maps"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	wbActionTicketLife = time.Minute
	wbMaxTickets       = 256
	wbActionCookie     = "collie_wb_action"
)

type wbActionTicket struct {
	session [32]byte
	module  string
	program wbActionProgram
	request extproto.WorkbenchActionRequest
	expires time.Time
}

type wbActionProgram struct {
	run   *extRun
	peer  *extproto.Peer
	pid   int
	since string
}

func (s *Server) setWBActionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: wbActionCookie, Value: value, Path: "/api", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.requestScheme(r) == "https",
	})
}

// Browser cookies and Fetch Metadata keep the endpoint off the bearer-token
// paths used by agents and paired computers.
func (s *Server) wbBrowser(w http.ResponseWriter, r *http.Request, prepare bool) ([32]byte, string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	c, _, ok := requestTokenCookie(r)
	master, d := s.identity(r)
	site, origin := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin")
	// Plain HTTP on a LAN can omit Fetch Metadata. Its Origin still identifies
	// the page that made this POST.
	sameOrigin := site == "same-origin" && origin != "" && origin != "null" && !crossSite(r) ||
		site == "" && origin == s.requestScheme(r)+"://"+r.Host
	if !ok || !sameOrigin || (!master && (d == nil || d.Kind != "browser")) {
		writeJSON(w, 403, map[string]string{"error": "请在当前 Duomu 页面确认操作"})
		return [32]byte{}, "", false
	}
	// The master login cookie can be shared by distinct browsers. Bind the
	// ticket to a nonce issued to this browser as well as its login.
	nonce, nonceErr := r.Cookie(wbActionCookie)
	if nonceErr != nil || nonce.Value == "" {
		if !prepare {
			wbActionUnavailable(w)
			return [32]byte{}, "", false
		}
		nonce = &http.Cookie{Value: rand.Text()}
		s.setWBActionCookie(w, r, nonce.Value, 0)
	}
	device := "master"
	if d != nil {
		device = d.ID
	}
	return sha256.Sum256([]byte(c.Value + "\x00" + nonce.Value)), device, true
}

func (s *Server) wbWritable(id string) (wbExtensionTarget, wbActionProgram) {
	m, ok := s.currentSuper().wb.module(id)
	if !ok || m.Kind != wbKindExtension || !s.workbenchOn() {
		return wbExtensionTarget{}, wbActionProgram{}
	}
	t := s.currentExt().wbTarget(m.Extension)
	if t.run == nil || !t.supports(wbCapAction) || t.NoWrites {
		return t, wbActionProgram{}
	}
	t.run.mu.Lock()
	defer t.run.mu.Unlock()
	return t, wbActionProgram{run: t.run, peer: t.run.peer, pid: t.run.proc.PID, since: t.run.proc.Since}
}

func (s *Server) wbPrepare(w http.ResponseWriter, r *http.Request) {
	session, _, ok := s.wbBrowser(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	t, program := s.wbWritable(id)
	if program.peer == nil || !wbIDRe.MatchString(in.Action) {
		wbActionUnavailable(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), wbFetchTimeout)
	defer cancel()
	var view extproto.WorkbenchView
	if err := wbCall(ctx, program.peer.Call, extproto.MWorkbenchRender, t.request(), &view, extproto.WorkbenchMaxView); err != nil ||
		view.Version != extproto.WorkbenchVersion || validateWBView(&view, true) != nil || !wbOffersAction(view, in.Action) {
		wbActionUnavailable(w)
		return
	}
	ref := rand.Text()
	req := extproto.WorkbenchActionRequest{
		WorkbenchViewRequest: t.request(), Phase: "prepare", Action: in.Action, OperationID: ref,
	}
	var preview extproto.WorkbenchPreview
	if err := wbCall(ctx, program.peer.Call, extproto.MWorkbenchAction, req, &preview, extproto.WorkbenchMaxView); err != nil ||
		preview.Expected == "" || len(preview.Expected) > 1024 || preview.Title == "" || preview.Detail == "" ||
		utf8.RuneCountInString(preview.Title) > 160 || utf8.RuneCountInString(preview.Detail) > 2000 {
		wbActionUnavailable(w)
		return
	}
	req.Phase, req.Expected = "execute", preview.Expected
	if _, current := s.wbWritable(id); current != program {
		wbActionUnavailable(w)
		return
	}
	expires := time.Now().Add(wbActionTicketLife)
	if !s.currentSuper().wb.addTicket(ref, wbActionTicket{session, id, program, req, expires}) {
		writeJSON(w, 429, map[string]string{"error": "待确认操作过多，请稍后重试"})
		return
	}
	writeJSON(w, 200, map[string]any{"ticket": ref, "title": preview.Title, "detail": preview.Detail, "expires_at": expires})
}

func wbOffersAction(view extproto.WorkbenchView, id string) bool {
	for _, sec := range view.Sections {
		if slices.ContainsFunc(sec.Rows, func(row extproto.WorkbenchRow) bool {
			return row.Action != nil && row.Action.ID == id && !row.Action.Disabled
		}) {
			return true
		}
	}
	return false
}

func (wb *workbench) addTicket(ref string, ticket wbActionTicket) bool {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(wb.tickets, func(_ string, v wbActionTicket) bool { return !now.Before(v.expires) })
	if len(wb.tickets) >= wbMaxTickets {
		return false
	}
	ensureMap(&wb.tickets)
	wb.tickets[ref] = ticket
	return true
}

func (wb *workbench) takeTicket(ref, module string, session [32]byte) (wbActionTicket, bool) {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	t, ok := wb.tickets[ref]
	if !ok || t.session != session || t.module != module {
		return wbActionTicket{}, false
	}
	delete(wb.tickets, ref)
	return t, time.Now().Before(t.expires)
}

func (s *Server) wbExecute(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	session, device, ok := s.wbBrowser(w, r, false)
	if !ok {
		return
	}
	var in struct {
		Ticket string `json:"ticket"`
	}
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	ticket, ok := curSup.wb.takeTicket(in.Ticket, id, session)
	t, program := s.wbWritable(id)
	if !ok || program.peer == nil || program != ticket.program {
		wbActionUnavailable(w)
		return
	}
	if _, busy := curSup.wb.executing.LoadOrStore(id, struct{}{}); busy {
		writeJSON(w, 409, map[string]string{"error": "此模块已有操作正在执行，请刷新状态后再试"})
		return
	}
	defer curSup.wb.executing.Delete(id)
	ctx, cancel := context.WithTimeout(r.Context(), wbFetchTimeout)
	defer cancel()
	var result extproto.WorkbenchActionResult
	err := wbCall(ctx, program.peer.Call, extproto.MWorkbenchAction, ticket.request, &result, extproto.WorkbenchMaxView)
	confirmed := err == nil && result.Message != "" && utf8.RuneCountInString(result.Message) <= 500
	log.Printf("workbench: extension %s action from device %s, confirmed=%t", t.run.man.ID, device, confirmed)
	if !confirmed {
		writeJSON(w, 502, map[string]string{"error": "结果未确认，请刷新状态后再决定是否重试"})
		return
	}
	writeJSON(w, 200, result)
}

func wbActionUnavailable(w http.ResponseWriter) {
	writeJSON(w, 409, map[string]string{"error": "操作已失效或当前不可用，请刷新视图"})
}
