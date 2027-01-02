package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The departments whose members may be answered from the owner's own material.
// The list lives in the hub's database only, so a standby gets it with the
// rest. A new one is a proposal until the owner confirms it on the page.
const (
	askerDepartmentsPath        = "/api/super/asker-departments"
	askerDepartmentsKey         = "asker_departments"
	askerDepartmentsProposedKey = "asker_departments_proposed"
	askerDepartmentsLimit       = 1000
	askerDepartmentNameRunes    = 200
)

type askerDepartment struct {
	ID   string `json:"id"`   // in the company's register, where Feishu's profiles use others
	Name string `json:"name"` // the full one from the top down; it decides
}

type askerDepartmentList struct {
	At          time.Time         `json:"at"`
	Departments []askerDepartment `json:"departments"`
}

func (l askerDepartmentList) check() error {
	return l.checkIDs(false)
}

func (l askerDepartmentList) checkProposal() error {
	return l.checkIDs(true)
}

func (l askerDepartmentList) checkIDs(requireID bool) error {
	if len(l.Departments) == 0 || len(l.Departments) > askerDepartmentsLimit {
		return fmt.Errorf("名单要有 1 到 %d 个部门", askerDepartmentsLimit)
	}
	seenID := map[string]bool{}
	seenName := map[string]bool{}
	for i, d := range l.Departments {
		switch {
		case requireID && d.ID == "" || d.ID != "" && !larkInboxNumericID.MatchString(d.ID):
			return fmt.Errorf("第 %d 个部门的 ID 不对", i+1)
		case d.ID != "" && seenID[d.ID] || seenName[d.Name]:
			return fmt.Errorf("第 %d 个部门重复了", i+1)
		case d.Name == "" || strings.TrimSpace(d.Name) != d.Name || utf8.RuneCountInString(d.Name) > askerDepartmentNameRunes || strings.ContainsFunc(d.Name, unicode.IsControl):
			return fmt.Errorf("第 %d 个部门的名字不对", i+1)
		}
		if d.ID != "" {
			seenID[d.ID] = true
		}
		seenName[d.Name] = true
	}
	return nil
}

// digest ties the owner's confirmation to the very list they were shown.
func (l askerDepartmentList) digest() (string, error) {
	b, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return sha256Hex(b), nil
}

func (l askerDepartmentList) names() []string {
	names := make([]string, len(l.Departments))
	for i, d := range l.Departments {
		names[i] = d.Name
	}
	return names
}

// without names the departments of l that other doesn't have.
func (l askerDepartmentList) without(other askerDepartmentList) []string {
	known := map[string]bool{}
	for _, name := range other.names() {
		known[name] = true
	}
	return slices.DeleteFunc(l.names(), func(name string) bool { return known[name] })
}

// loadAskerDepartments reads a stored list; one that isn't there is empty, and
// one that is damaged in any part is an error as a whole.
func loadAskerDepartments(ctx context.Context, db *sql.DB, key string) (askerDepartmentList, error) {
	var raw string
	err := db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, key).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return askerDepartmentList{}, err
	}
	return decodeAskerDepartments(raw)
}

func decodeAskerDepartments(raw string) (askerDepartmentList, error) {
	var l askerDepartmentList
	if raw == "" {
		return l, nil
	}
	if json.Unmarshal([]byte(raw), &l) != nil || l.check() != nil || l.At.IsZero() {
		return askerDepartmentList{}, errors.New("the stored department list is damaged")
	}
	return l, nil
}

type askerDepartmentsProposal struct {
	At      time.Time `json:"at"`
	Count   int       `json:"count"`
	Added   []string  `json:"added"`
	Removed []string  `json:"removed"`
	Digest  string    `json:"digest"`
}

// askerDepartmentsDigest stands for the current list as it is stored, readable
// or not; it is empty if there is none.
func askerDepartmentsDigest(db *sql.DB) (string, error) {
	raw, err := kbKVString(db, askerDepartmentsKey)
	if err != nil || raw == "" {
		return "", err
	}
	return sha256Hex([]byte(raw)), nil
}

type askerDepartmentsView struct {
	At          *time.Time                `json:"at,omitempty"`
	Count       int                       `json:"count"`
	Departments []string                  `json:"departments"`
	Digest      string                    `json:"digest,omitempty"`  // askerDepartmentsDigest of the current list
	Problem     string                    `json:"problem,omitempty"` // why nobody is let through: damaged or none
	Proposed    *askerDepartmentsProposal `json:"proposed,omitempty"`
}

func (s *Server) askerDepartmentsRoutes(mux *http.ServeMux) {
	mux.Handle("GET "+askerDepartmentsPath, s.auth(http.HandlerFunc(s.getAskerDepartments)))
	mux.Handle("POST "+askerDepartmentsPath+"/proposal", s.auth(http.HandlerFunc(s.proposeAskerDepartments)))
	mux.Handle("POST "+askerDepartmentsPath, s.auth(http.HandlerFunc(s.confirmAskerDepartments)))
}

func (s *Server) askerDepartmentsView(ctx context.Context) (askerDepartmentsView, error) {
	curSup := s.currentSuper()
	var v askerDepartmentsView
	// Read before the list: if that changes in between, the digest is of none
	// that the page shows and saving with it is refused.
	digest, err := askerDepartmentsDigest(curSup.db)
	if err != nil {
		return v, err
	}
	v.Digest = digest
	v.Departments = []string{}
	current, err := loadAskerDepartments(ctx, curSup.db, askerDepartmentsKey)
	switch {
	case ctx.Err() != nil:
		return v, ctx.Err()
	case err != nil:
		v.Problem = "damaged"
	case len(current.Departments) == 0:
		v.Problem = "none"
	default:
		v.At, v.Count, v.Departments = &current.At, len(current.Departments), current.names()
	}
	proposed, err := loadAskerDepartments(ctx, curSup.db, askerDepartmentsProposedKey)
	if err != nil || len(proposed.Departments) == 0 {
		return v, err
	}
	proposal, err := proposed.digest()
	if err != nil {
		return v, err
	}
	v.Proposed = &askerDepartmentsProposal{At: proposed.At, Count: len(proposed.Departments),
		Added: proposed.without(current), Removed: current.without(proposed), Digest: proposal}
	return v, nil
}

func (s *Server) writeAskerDepartments(w http.ResponseWriter, r *http.Request) {
	view, err := s.askerDepartmentsView(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) getAskerDepartments(w http.ResponseWriter, r *http.Request) {
	if s.humanLeaderAction(w, r) {
		s.writeAskerDepartments(w, r)
	}
}

// proposeAskerDepartments is open to agents: it changes nothing for anyone who
// asks, and what it tells is only how the caller's own list compares.
func (s *Server) proposeAskerDepartments(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var in askerDepartmentList
	if !decode(w, r, &in) {
		return
	}
	if err := in.checkProposal(); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	in.At = curSup.now().UTC()
	slices.SortFunc(in.Departments, func(a, b askerDepartment) int { return strings.Compare(a.Name, b.Name) })
	if err := s.saveAskerDepartmentsProposal(in); err != nil {
		queuedWriteError(w, err)
		return
	}
	current, err := loadAskerDepartments(r.Context(), curSup.db, askerDepartmentsKey)
	if err != nil {
		current = askerDepartmentList{} // damaged counts as none; the page says so
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"count": len(in.Departments), "added": len(in.without(current)), "removed": len(current.without(in)),
	})
}

// saveAskerDepartmentsProposal waits for a confirmation in progress, which
// removes the proposal it has read.
func (s *Server) saveAskerDepartmentsProposal(l askerDepartmentList) error {
	sup := s.currentSuper()
	sup.mu.Lock()
	defer sup.mu.Unlock()
	return kbPutKV(sup.db, askerDepartmentsProposedKey, l)
}

func (s *Server) confirmAskerDepartments(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var in struct {
		Digest      string   `json:"digest"`
		Departments []string `json:"departments"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Departments != nil {
		s.saveAskerDepartments(w, r, in.Digest, in.Departments)
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	proposed, err := loadAskerDepartments(r.Context(), sp.db, askerDepartmentsProposedKey)
	if err != nil {
		fail(w, err)
		return
	}
	digest, err := proposed.digest()
	if err != nil {
		fail(w, err)
		return
	}
	if len(proposed.Departments) == 0 || in.Digest != digest {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the proposed list was changed", "code": "changed"})
		return
	}
	proposed.At = sp.now().UTC()
	tx, err := sp.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	if err := kbPutKV(tx, askerDepartmentsKey, proposed); err != nil {
		queuedWriteError(w, err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsProposedKey); err != nil {
		queuedWriteError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		queuedWriteError(w, err)
		return
	}
	s.writeAskerDepartments(w, r)
}

func (s *Server) saveAskerDepartments(w http.ResponseWriter, r *http.Request, digest string, rawNames []string) {
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	shown, err := askerDepartmentsDigest(sp.db)
	if err != nil {
		fail(w, err)
		return
	}
	if digest != shown {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the department list was changed elsewhere", "code": "changed"})
		return
	}
	current, curErr := loadAskerDepartments(r.Context(), sp.db, askerDepartmentsKey)
	existingID := map[string]string{}
	if curErr == nil {
		for _, d := range current.Departments {
			if d.ID != "" {
				existingID[d.Name] = d.ID
			}
		}
	}
	seen := map[string]bool{}
	next := askerDepartmentList{Departments: make([]askerDepartment, 0, len(rawNames))}
	for i, raw := range rawNames {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		if utf8.RuneCountInString(name) > askerDepartmentNameRunes || strings.ContainsFunc(name, unicode.IsControl) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid department name", "code": "department_name_invalid", "line": i + 1})
			return
		}
		seen[name] = true
		next.Departments = append(next.Departments, askerDepartment{ID: existingID[name], Name: name})
	}
	switch {
	case len(next.Departments) == 0:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the department list is empty", "code": "empty_departments"})
		return
	case len(next.Departments) > askerDepartmentsLimit:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "too many departments", "code": "too_many_departments"})
		return
	}
	slices.SortFunc(next.Departments, func(a, b askerDepartment) int { return strings.Compare(a.Name, b.Name) })
	if curErr == nil && slices.Equal(next.names(), current.names()) {
		s.writeAskerDepartments(w, r)
		return
	}
	next.At = sp.now().UTC()
	if err := kbPutKV(sp.db, askerDepartmentsKey, next); err != nil {
		queuedWriteError(w, err)
		return
	}
	s.writeAskerDepartments(w, r)
}
