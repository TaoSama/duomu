package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type nativeArchiveCatalog struct {
	rows       []nativeArchive
	incomplete []string
}

func (s *Server) readNativeArchives(ctx context.Context) nativeArchiveCatalog {
	var catalog nativeArchiveCatalog
	read := func(kind string, entries []nativeArchive, err error) {
		catalog.rows = append(catalog.rows, entries...)
		if err != nil {
			if ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
				log.Printf("read %s native archives: %v", kind, err)
			}
			if !slices.Contains(catalog.incomplete, kind) {
				catalog.incomplete = append(catalog.incomplete, kind)
			}
		}
	}
	codex, err := s.readCodexArchives(ctx)
	read("codex", codex, err)
	if err := ctx.Err(); err != nil {
		read("agy", nil, err)
		return catalog
	}
	desktopRoot := filepath.Join(s.home, ".gemini", "antigravity")
	for _, root := range slices.Compact([]string{desktopRoot, s.agyCLIHome()}) {
		if err := ctx.Err(); err != nil {
			read("agy", nil, err)
			break
		}
		entries, err := s.readAgyArchives(ctx, root, root != desktopRoot)
		read("agy", entries, err)
	}
	return catalog
}

func archiveReadDB(path string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(500)"}
	return sql.Open("sqlite", dsn.String())
}

func archiveColumns(ctx context.Context, db *sql.DB, query string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func (s *Server) readCodexArchives(ctx context.Context) ([]nativeArchive, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	legacy, legacyErr := s.legacyCodexArchives(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := s.codexStateDB()
	if path == "" {
		return legacy, legacyErr
	}
	db, err := archiveReadDB(path)
	if err != nil {
		return nil, errors.Join(legacyErr, err)
	}
	defer db.Close()
	cols, err := archiveColumns(ctx, db, `SELECT name FROM pragma_table_info('threads')`)
	if err != nil {
		return nil, errors.Join(legacyErr, err)
	}
	if !cols["id"] || !cols["archived"] {
		return legacy, legacyErr
	}
	names := []string{}
	for _, col := range []string{"name", "title", "first_user_message"} {
		if cols[col] {
			names = append(names, "NULLIF("+col+", '')")
		}
	}
	title := "''"
	if len(names) > 0 {
		title = "COALESCE(" + strings.Join(names, ",") + ",'')"
	}
	cwd, stamp := "''", "1"
	if cols["cwd"] {
		cwd = "COALESCE(cwd,'')"
	}
	for _, col := range []string{"updated_at", "updated_at_ms", "archived_at", "archived_at_ms"} {
		if cols[col] {
			expr := col
			if !strings.HasSuffix(col, "_ms") {
				expr += "*1000"
			}
			stamp = "COALESCE(NULLIF(" + expr + ",0)," + stamp + ")"
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT id,COALESCE(archived,0),`+title+`,`+cwd+`,`+stamp+` FROM threads`)
	if err != nil {
		return nil, errors.Join(legacyErr, err)
	}
	defer rows.Close()
	var list []nativeArchive
	known := make(map[string]bool, len(legacy))
	for _, entry := range legacy {
		known[entry.ID] = false
	}
	for rows.Next() {
		a := nativeArchive{Kind: "codex", Surface: surfaceCLI}
		var archived int
		if err := rows.Scan(&a.ID, &archived, &a.Title, &a.Cwd, &a.At); err != nil {
			return nil, errors.Join(legacyErr, err)
		}
		if _, found := known[a.ID]; found {
			known[a.ID] = true
		}
		if archived != 1 || s.isWorkbenchRouterDir(a.Cwd) || isWBAskPrompt(a.Title) {
			continue
		}
		a.Title = messageTitle(a.Title)
		if validLifecycleSession(a.ID) {
			list = append(list, a)
		}
	}
	if err := rows.Err(); err != nil {
		return list, errors.Join(legacyErr, err)
	}
	for _, entry := range legacy {
		if !known[entry.ID] {
			list = append(list, entry)
		}
	}
	return list, legacyErr
}

var archivedRolloutName = regexp.MustCompile(`^rollout-.*-([0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12})\.jsonl(?:\.zst)?$`)

func (s *Server) legacyCodexArchives(ctx context.Context) ([]nativeArchive, error) {
	var list []nativeArchive
	seen := map[string]bool{}
	var errs []error
	for _, root := range s.codexRoots() {
		if err := ctx.Err(); err != nil {
			return list, err
		}
		archiveRoot := filepath.Join(root, "archived_sessions")
		err := filepath.WalkDir(archiveRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			id := archivedRolloutName.FindStringSubmatch(d.Name())
			if len(id) == 0 {
				return nil
			}
			if seen[id[1]] {
				return nil // same archived thread in a later home: primary wins
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				seen[id[1]] = true
				list = append(list, nativeArchive{Kind: "codex", ID: id[1], At: info.ModTime().UnixMilli(), Surface: surfaceCLI})
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // this home has no archived_sessions directory
			}
			errs = append(errs, err)
		}
	}
	return list, errors.Join(errs...)
}

func (s *Server) readAgyArchives(ctx context.Context, root string, cli bool) ([]nativeArchive, error) {
	path := filepath.Join(root, "conversation_summaries.db")
	if !isFile(path) {
		return nil, nil
	}
	db, err := archiveReadDB(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	cols, err := archiveColumns(ctx, db, `SELECT name FROM pragma_table_info('conversations_fts')`)
	if err != nil || !cols["archived"] {
		return nil, err
	}
	meta, err := archiveColumns(ctx, db, `SELECT name FROM pragma_table_info('conversation_summaries')`)
	if err != nil {
		return nil, err
	}
	field := func(name string) string {
		if meta["conversation_id"] && meta[name] {
			return "COALESCE(s." + name + ",'')"
		}
		return "''"
	}
	join := ""
	if meta["conversation_id"] {
		join = " LEFT JOIN conversation_summaries s ON s.conversation_id=f.conversation_id"
	}
	rows, err := db.QueryContext(ctx, `SELECT f.conversation_id,`+field("title")+","+field("preview")+","+
		field("workspace_uris")+","+field("last_modified_time")+","+field("source")+
		` FROM conversations_fts f`+join+` WHERE f.chunk_index=-1 AND f.archived=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []nativeArchive
	for rows.Next() {
		a := nativeArchive{Kind: "agy", Surface: surfaceCLI}
		var title, preview, uris, source string
		var modified any
		if err := rows.Scan(&a.ID, &title, &preview, &uris, &modified, &source); err != nil {
			return list, err
		}
		var workspaces []string
		if json.Unmarshal([]byte(uris), &workspaces) != nil || len(workspaces) == 0 {
			continue // archived rows without a known workspace cannot be classified
		}
		for i, uri := range workspaces {
			workspaces[i] = decodeWorkspaceURI(uri)
		}
		a.Cwd = workspaces[0]
		if title == "" {
			title = preview
		}
		if !validLifecycleSession(a.ID) || a.Cwd == "" || slices.ContainsFunc(workspaces, s.isWorkbenchRouterDir) || isWBAskPrompt(title) {
			continue
		}
		if !cli && agySurface(source) != surfaceCLI {
			a.Surface = surfaceDesktop
		}
		a.Title = messageTitle(title)
		if at := sqlTime(modified); !at.IsZero() {
			a.At = at.UnixMilli()
		} else if info, err := os.Stat(filepath.Join(root, "conversations", a.ID+".db")); err == nil {
			a.At = info.ModTime().UnixMilli()
		} else if info, err := os.Stat(path); err == nil {
			a.At = info.ModTime().UnixMilli()
		}
		list = append(list, a)
	}
	return list, rows.Err()
}
