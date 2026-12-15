package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type claudeDeleteFile struct {
	root   *os.Root
	name   string
	info   os.FileInfo
	config string
}

func (s *Server) archivedClaudeSize(ctx context.Context, entry sessionLifecycle) (int64, error) {
	file, err := s.claudeDeleteTranscript(ctx, entry.Session)
	if err != nil {
		return 0, err
	}
	defer file.root.Close()
	return file.info.Size(), nil
}

func (s *Server) claudeDeleteTranscript(ctx context.Context, id string) (*claudeDeleteFile, error) {
	var match *claudeDeleteFile
	for _, dir := range s.claudeConfigDirs("") {
		file, err := claudeDeleteInProjects(ctx, dir, id)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || match != nil {
			if match != nil {
				match.root.Close()
			}
			if file != nil {
				file.root.Close()
			}
			return nil, errors.Join(errArchiveIdentity, err)
		}
		match = file
	}
	if match == nil {
		return nil, fs.ErrNotExist
	}
	return match, nil
}

func claudeDeleteInProjects(ctx context.Context, config, id string) (*claudeDeleteFile, error) {
	root, err := os.OpenRoot(config)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat("projects")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errArchiveIdentity
	}
	projects, err := root.OpenRoot("projects")
	if err != nil {
		return nil, err
	}
	defer projects.Close()
	dirs, err := fs.ReadDir(projects.FS(), ".")
	if err != nil {
		return nil, err
	}
	var match *claudeDeleteFile
	basename := id + ".jsonl"
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			if match != nil {
				match.root.Close()
			}
			return nil, err
		}
		name := filepath.Join(dir.Name(), basename)
		if !dir.IsDir() {
			if dir.Type()&fs.ModeSymlink != 0 {
				if _, err := projects.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
					if match != nil {
						match.root.Close()
					}
					return nil, errors.Join(errArchiveIdentity, err)
				}
			}
			continue
		}
		info, err := projects.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || match != nil {
			if match != nil {
				match.root.Close()
			}
			return nil, errors.Join(errArchiveIdentity, err)
		}
		folder, err := projects.OpenRoot(dir.Name())
		if err != nil {
			return nil, err
		}
		match = &claudeDeleteFile{root: folder, name: basename, info: info, config: config}
	}
	if match == nil {
		return nil, fs.ErrNotExist
	}
	return match, nil
}

func (s *Server) deleteArchivedClaude(ctx context.Context, entry sessionLifecycle) error {
	index, err := claudeArchiveIndex(s.claudeDesktopDirs(), entry.Session)
	if err != nil {
		return err
	}
	file, err := s.claudeDeleteTranscript(ctx, entry.Session)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	config, cwd := claudeRoot(s.home), ""
	if file != nil {
		defer file.root.Close()
		config = file.config
		cwd, err = file.claudeDeleteIdentity(entry.Session)
		if err != nil {
			return err
		}
	}
	if index == "" && file != nil && (entry.Surface == surfaceDesktop || entry.ArchivedAt.IsZero()) {
		return errArchiveVersion
	}
	var desktop *claudeDeleteFile
	if index != "" {
		desktop, err = s.openArchivedClaudeIndex(index, entry.Session)
		if err != nil {
			return err
		}
		defer desktop.root.Close()
	}
	ids, err := readClaudeSchedules(cwd)
	if err != nil || ids[entry.Session] {
		return errArchiveOccupied
	}
	if err := s.checkClaudeArchiveWriter(ctx, config, entry.Session, index != ""); err != nil {
		return err
	}
	if file != nil {
		if err := file.remove(); err != nil {
			return err
		}
	}
	if desktop != nil {
		return desktop.remove()
	}
	return nil // Idempotent after a lost reply.
}

func (s *Server) openArchivedClaudeIndex(path, id string) (*claudeDeleteFile, error) {
	// The existing desktop index lookup matches by cliSessionId. Before
	// removing it, bind the parent to the application root and reject links.
	for _, app := range s.claudeDesktopDirs() {
		rel, err := filepath.Rel(app, path)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		root, err := os.OpenRoot(app)
		if err != nil {
			return nil, err
		}
		indexDir := filepath.Dir(rel)
		for _, part := range strings.Split(indexDir, string(filepath.Separator)) {
			info, err := root.Lstat(part)
			if err != nil || !info.IsDir() {
				root.Close()
				return nil, errors.Join(errArchiveIdentity, err)
			}
			next, err := root.OpenRoot(part)
			root.Close()
			if err != nil {
				return nil, err
			}
			root = next
		}
		name := filepath.Base(rel)
		fi, err := root.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() {
			root.Close()
			return nil, errors.Join(errArchiveIdentity, err)
		}
		data, err := fs.ReadFile(root.FS(), name)
		var index claudeDesktopJSON
		if err != nil || json.Unmarshal(data, &index) != nil || index.CliSessionID != id {
			root.Close()
			return nil, errArchiveIdentity
		}
		if !index.Archived {
			root.Close()
			return nil, errArchiveVersion
		}
		if index.ScheduledTaskID != "" {
			root.Close()
			return nil, errArchiveOccupied
		}
		return &claudeDeleteFile{root: root, name: name, info: fi}, nil
	}
	return nil, errArchiveIdentity
}

func (file *claudeDeleteFile) claudeDeleteIdentity(id string) (string, error) {
	f, err := file.root.Open(file.name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(file.info, info) {
		return "", errors.Join(errArchiveIdentity, err)
	}
	lines := bufio.NewScanner(io.LimitReader(f, titleScanBytes))
	lines.Buffer(make([]byte, 4096), titleScanBytes)
	for lines.Scan() {
		var row struct {
			Session string `json:"sessionId"`
			Cwd     string `json:"cwd"`
		}
		if json.Unmarshal(lines.Bytes(), &row) == nil && row.Session == id && filepath.IsAbs(row.Cwd) {
			return row.Cwd, nil
		}
	}
	return "", errors.Join(errArchiveIdentity, lines.Err())
}

func (file *claudeDeleteFile) remove() error {
	now, err := file.root.Lstat(file.name)
	if err != nil || !os.SameFile(file.info, now) || !now.ModTime().Equal(file.info.ModTime()) || now.Size() != file.info.Size() {
		return errors.Join(errArchiveOccupied, err)
	}
	return file.root.Remove(file.name)
}

func claudeDesktopProcess(p *proc) bool {
	command := strings.Join(p.args, " ")
	return strings.Contains(command, "/Claude.app/Contents/") || strings.Contains(command, "/Claude-3p.app/Contents/")
}

func (s *Server) checkClaudeArchiveWriter(ctx context.Context, config, id string, desktop bool) error {
	if s.claudeSessionLive(id, config) {
		return errArchiveOccupied
	}
	ps, err := listProcsContext(ctx)
	if err != nil {
		return err
	}
	regs := claudeProcessRegistrations(ps, s.claudeRegsIn(s.claudeConfigDirs(config)...))
	for pid, p := range ps {
		if desktop && claudeDesktopProcess(p) {
			return errArchiveOccupied
		}
		if p.name != "claude" {
			continue
		}
		launch := readLaunch(pid)
		if launch == nil {
			if alive(pid) {
				return errArchiveOccupied
			}
			continue
		}
		// Even before registering, an explicit resume names the target.
		for _, arg := range launch.args {
			if arg == id || strings.HasSuffix(arg, "="+id) {
				return errArchiveOccupied
			}
		}
		if reg := regs[pid]; reg != nil && reg.SessionID != id {
			continue
		}
		processConfig := launch.env["CLAUDE_CONFIG_DIR"]
		if processConfig == "" && launch.env["HOME"] != "" {
			processConfig = filepath.Join(launch.env["HOME"], ".claude")
		}
		if config != "" && filepath.IsAbs(processConfig) {
			target, tErr := os.Stat(config)
			other, oErr := os.Stat(processConfig)
			if tErr == nil && oErr == nil && !os.SameFile(target, other) {
				continue
			}
		}
		return errArchiveOccupied
	}
	return ctx.Err()
}
