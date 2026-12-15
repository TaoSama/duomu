package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	nodeLarkApplyPermPath  = "/api/node/lark-apply-permission"
	nodeLarkWhoamiPath     = "/api/node/lark-whoami"
	maxLarkPermRemarkRunes = 200
	larkPermAppliedTTL     = 7 * 24 * time.Hour
	maxLarkPermStored      = 500
	larkWhoamiCacheTTL     = 5 * time.Minute
	larkWhoamiMissTTL      = 1 * time.Minute
	larkWhoamiTimeout      = 3 * time.Second
)

var larkApplyPermKinds = map[string]bool{
	"docx":     true,
	"doc":      true,
	"sheet":    true,
	"bitable":  true,
	"wiki":     true,
	"slides":   true,
	"mindnote": true,
	"file":     true,
}

type larkPermApplied struct {
	Perm      string `json:"perm"`
	Remark    string `json:"remark,omitempty"`
	AppliedAt int64  `json:"applied_at"`
}

type larkPermApplyMeta struct {
	Supported bool             `json:"supported"`
	UserName  string           `json:"user_name,omitempty"`
	Applied   *larkPermApplied `json:"applied,omitempty"`
}

type larkArtifactApplyPermRequest struct {
	larkArtifactReadRequest
	Perm   string `json:"perm"`
	Remark string `json:"remark,omitempty"`
}

type nodeLarkApplyPermReq struct {
	Token  string `json:"token"`
	Type   string `json:"type"`
	Perm   string `json:"perm"`
	Remark string `json:"remark,omitempty"`
}

type nodeLarkWhoamiResp struct {
	UserName string `json:"user_name,omitempty"`
	nodeLarkOutcome
}

type larkPermState struct {
	mu            sync.Mutex
	inflight      map[string]bool
	mem           map[string]larkPermApplied
	whoamiMachine string
	whoamiName    string
	whoamiAt      time.Time
}

func (p *larkPermState) acquire(canonical string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight == nil {
		p.inflight = make(map[string]bool)
	}
	if p.inflight[canonical] {
		return false
	}
	p.inflight[canonical] = true
	return true
}

func (p *larkPermState) release(canonical string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inflight, canonical)
}

func validateLarkApplyPermInput(perm, remark string) (string, string, error) {
	perm = strings.TrimSpace(perm)
	if perm != "view" && perm != "edit" {
		return "", "", larkReadError(http.StatusBadRequest, "权限类型无效，仅支持申请阅读或编辑权限")
	}
	remark = strings.TrimSpace(remark)
	if utf8.RuneCountInString(remark) > maxLarkPermRemarkRunes {
		return "", "", larkReadError(http.StatusBadRequest, "备注不能超过 200 个字符")
	}
	if strings.IndexFunc(remark, unicode.IsControl) >= 0 {
		return "", "", larkReadError(http.StatusBadRequest, "备注包含无效控制字符")
	}
	return perm, remark, nil
}

func validateNodeLarkApplyPerm(req nodeLarkApplyPermReq) (nodeLarkApplyPermReq, error) {
	if !larkObjectToken.MatchString(req.Token) || !larkApplyPermKinds[req.Type] {
		return nodeLarkApplyPermReq{}, larkReadError(http.StatusBadRequest, "文档参数无效")
	}
	perm, remark, err := validateLarkApplyPermInput(req.Perm, req.Remark)
	if err != nil {
		return nodeLarkApplyPermReq{}, err
	}
	req.Perm, req.Remark = perm, remark
	return req, nil
}

func larkApplyPermArgs(req nodeLarkApplyPermReq) []string {
	args := []string{"drive", "+apply-permission", "--token", req.Token, "--type", req.Type, "--perm", req.Perm}
	if req.Remark != "" {
		// Use --remark=VALUE so a remark starting with '-' is never parsed as a flag.
		args = append(args, "--remark="+req.Remark)
	}
	return append(args, "--as", "user", "--format", "json")
}

func (s *Server) superLarkArtifactApplyPerm(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	var req larkArtifactApplyPermRequest
	if !decode(w, r, &req) {
		return
	}
	perm, remark, err := validateLarkApplyPermInput(req.Perm, req.Remark)
	if err != nil {
		writeLarkArtifactReadError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkArtifactReadTimeout)
	defer cancel()
	ref, err := s.resolveLarkArtifactSource(ctx, req.larkArtifactReadRequest)
	if err == nil && !s.larkArtifactsEnabled() {
		err = larkReadError(http.StatusNotFound, "飞书链接产物不可用")
	}
	if err == nil && !larkApplyPermKinds[ref.kind] {
		err = larkReadError(http.StatusUnprocessableEntity, "此类飞书链接暂不支持在线申请权限")
	}
	if err != nil {
		writeLarkArtifactReadError(w, err)
		return
	}
	if !s.larkPerm.acquire(ref.canonical) {
		writeLarkArtifactReadError(w, larkReadError(http.StatusConflict, "权限申请正在提交中，请勿重复点击"))
		return
	}
	defer s.larkPerm.release(ref.canonical)

	err = s.applyLarkPermission(ctx, ref, perm, remark)
	if err != nil {
		writeLarkArtifactReadError(w, err)
		return
	}
	applied := larkPermApplied{
		Perm:      perm,
		Remark:    remark,
		AppliedAt: time.Now().Unix(),
	}
	s.saveLarkPermApplied(ref.canonical, applied)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "applied": applied})
}

func (s *Server) applyLarkPermission(ctx context.Context, ref larkArtifactRef, perm, remark string) error {
	payload := nodeLarkApplyPermReq{Token: ref.token, Type: ref.kind, Perm: perm, Remark: remark}
	var raw []byte
	var runErr error
	if machine := s.larkReadMachine(); machine != "" {
		raw, runErr = s.runNodeLarkApplyPerm(ctx, machine, payload)
	} else {
		raw, runErr = s.localLarkCLI(ctx, larkApplyPermArgs(payload))
		if errors.Is(runErr, errLarkCLIMissing) {
			return larkReadError(http.StatusServiceUnavailable, "飞书扩展所在的 hub 尚未安装飞书读取工具 lark-cli")
		}
	}
	if len(raw) > maxLarkArtifactOutput {
		return larkReadError(http.StatusBadGateway, "飞书权限申请返回结果异常")
	}
	return decodeLarkApplyPermEnvelope(raw, runErr)
}

func (s *Server) runNodeLarkApplyPerm(ctx context.Context, machine string, req nodeLarkApplyPermReq) ([]byte, error) {
	var out nodeLarkRead
	if err := s.callLarkNode(ctx, machine, nodeLarkApplyPermPath, req, &out, &out.nodeLarkOutcome, "申请权限"); err != nil {
		return nil, err
	}
	if out.Failed {
		err := errors.New("lark-cli failed")
		if out.Stderr != "" {
			err = &larkCLIExecError{err: err, stderr: []byte(out.Stderr)}
		}
		return []byte(out.Stdout), err
	}
	return []byte(out.Stdout), nil
}

func (s *Server) nodeLarkApplyPermHandler(w http.ResponseWriter, r *http.Request) {
	var body nodeLarkApplyPermReq
	if !decode(w, r, &body) {
		return
	}
	req, err := validateNodeLarkApplyPerm(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out, runErr := s.localLarkCLI(r.Context(), larkApplyPermArgs(req))
	res := nodeLarkRead{Stdout: string(out)}
	if outcome, ok := nodeLarkOutcomeOf(runErr); !ok {
		res.Failed = true
		var execErr *larkCLIExecError
		if errors.As(runErr, &execErr) && len(execErr.stderr) > 0 {
			res.Stderr = string(execErr.stderr)
		}
	} else if outcome != (nodeLarkOutcome{}) {
		res = nodeLarkRead{nodeLarkOutcome: outcome}
	}
	writeJSON(w, http.StatusOK, res)
}

func decodeLarkApplyPermEnvelope(raw []byte, runErr error) error {
	var out larkCLIEnvelope
	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil {
		if runErr != nil {
			var readErr *larkArtifactReadError
			if errors.As(runErr, &readErr) {
				return readErr
			}
			if errEnv, ok := parseLarkStderrEnvelope(runErr); ok {
				return classifyLarkApplyPermFailure(errEnv)
			}
			return larkReadError(http.StatusBadGateway, "飞书权限申请暂时不可用")
		}
		return larkReadError(http.StatusBadGateway, "飞书权限申请返回了无法识别的结果")
	}
	if out.Identity != "" && out.Identity != "user" {
		return larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再申请权限")
	}
	if !out.OK || out.Error != nil {
		if out.Error == nil && runErr != nil {
			if errEnv, ok := parseLarkStderrEnvelope(runErr); ok {
				return classifyLarkApplyPermFailure(errEnv)
			}
		}
		return classifyLarkApplyPermFailure(out)
	}
	if out.Identity != "user" {
		return larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再申请权限")
	}
	if runErr != nil {
		return larkReadError(http.StatusBadGateway, "飞书权限申请未完成")
	}
	return nil
}

func classifyLarkApplyPermFailure(out larkCLIEnvelope) error {
	if out.Identity != "" && out.Identity != "user" {
		return larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再申请权限")
	}
	code, detail := "", ""
	if out.Error != nil {
		code = strings.Trim(strings.TrimSpace(string(out.Error.Code)), `"`)
		if code == "null" {
			code = ""
		}
		detail = strings.ToLower(strings.Join([]string{out.Error.Type, out.Error.Subtype, out.Error.Message}, " "))
	}
	switch {
	case code == "1063006":
		return larkReadError(http.StatusTooManyRequests, "今日对此文档的权限申请已达上限（每日最多 5 次），请明天再试或在飞书中联系所有者")
	case code == "1063007":
		return larkReadError(http.StatusUnprocessableEntity, "此文档暂不支持在线申请权限，可能已关闭申请或你已拥有对应权限，请在飞书中打开核对")
	case code == "1063002" || code == "1063004":
		return larkReadError(http.StatusForbidden, "当前组织或文档未开放权限申请，请在飞书中联系文档所有者")
	case code == "1063005":
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case code == "1066001" || code == "1066002":
		return larkReadError(http.StatusServiceUnavailable, "飞书权限服务暂时繁忙，请稍后重试")
	case code == "99991672" || code == "99991679" ||
		strings.Contains(detail, "scope") || strings.Contains(detail, "app_scope_not_applied"):
		return larkReadError(http.StatusConflict, "飞书用户授权缺少权限申请范围，请在运行飞书扩展的电脑上重新授权")
	default:
		return classifyLarkArtifactCLIError(out)
	}
}

func (s *Server) localLarkWhoami(ctx context.Context) ([]byte, error) {
	if s.larkWhoamiRun != nil {
		return s.larkWhoamiRun(ctx, []string{"whoami", "--as", "user"})
	}
	if s.larkArtifactRun != nil {
		return nil, nil
	}
	return runLarkCLI(ctx, s.home, []string{"whoami", "--as", "user"})
}

func (s *Server) nodeLarkWhoamiHandler(w http.ResponseWriter, r *http.Request) {
	out, err := s.localLarkWhoami(r.Context())
	if outcome, ok := nodeLarkOutcomeOf(err); ok && outcome != (nodeLarkOutcome{}) {
		writeJSON(w, http.StatusOK, nodeLarkWhoamiResp{nodeLarkOutcome: outcome})
		return
	}
	writeJSON(w, http.StatusOK, nodeLarkWhoamiResp{UserName: parseLarkWhoamiName(out)})
}

func parseLarkWhoamiName(raw []byte) string {
	var payload struct {
		Identity   string `json:"identity"`
		Available  bool   `json:"available"`
		OnBehalfOf struct {
			UserName string `json:"userName"`
		} `json:"onBehalfOf"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	if payload.Identity != "user" || !payload.Available {
		return ""
	}
	return strings.TrimSpace(payload.OnBehalfOf.UserName)
}

func (s *Server) larkWhoamiName(ctx context.Context) string {
	machine := s.larkReadMachine()
	// Avoid cross-test interference when a unit test injects a fake runner.
	useCache := s.larkWhoamiRun == nil && s.larkArtifactRun == nil
	if useCache {
		s.larkPerm.mu.Lock()
		if s.larkPerm.whoamiMachine == machine && !s.larkPerm.whoamiAt.IsZero() {
			ttl := larkWhoamiCacheTTL
			if s.larkPerm.whoamiName == "" {
				ttl = larkWhoamiMissTTL
			}
			if time.Since(s.larkPerm.whoamiAt) < ttl {
				name := s.larkPerm.whoamiName
				s.larkPerm.mu.Unlock()
				return name
			}
		}
		s.larkPerm.mu.Unlock()
	}

	wctx, cancel := context.WithTimeout(ctx, larkWhoamiTimeout)
	defer cancel()
	var name string
	if machine != "" {
		if s.herdr == nil {
			return ""
		}
		client, err := s.herdr.Client(machine)
		if err != nil {
			return ""
		}
		var out nodeLarkWhoamiResp
		if err := nodeJSON(wctx, client, http.MethodGet, nodeLarkWhoamiPath, nil, &out); err == nil {
			name = strings.TrimSpace(out.UserName)
		}
	} else {
		raw, err := s.localLarkWhoami(wctx)
		if err == nil {
			name = parseLarkWhoamiName(raw)
		}
	}
	if useCache {
		s.larkPerm.mu.Lock()
		s.larkPerm.whoamiMachine = machine
		s.larkPerm.whoamiName = name
		s.larkPerm.whoamiAt = time.Now()
		s.larkPerm.mu.Unlock()
	}
	return name
}

func (s *Server) larkPermMetaForForbidden(ctx context.Context, canonical string) larkPermApplyMeta {
	return larkPermApplyMeta{
		Supported: true,
		UserName:  s.larkWhoamiName(ctx),
		Applied:   s.larkPermApplied(canonical),
	}
}

func (s *Server) larkPermApplied(canonical string) *larkPermApplied {
	if canonical == "" {
		return nil
	}
	cutoff := time.Now().Add(-larkPermAppliedTTL).Unix()
	if s.sup != nil && s.sup.db != nil {
		var rec larkPermApplied
		err := s.sup.db.QueryRow(
			`SELECT perm, remark, applied_at FROM lark_perm_requests WHERE canonical = ?`, canonical,
		).Scan(&rec.Perm, &rec.Remark, &rec.AppliedAt)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				log.Printf("lark perm: query %s: %v", canonical, err)
			}
			return nil
		}
		if rec.AppliedAt < cutoff {
			if _, err := s.sup.db.Exec(`DELETE FROM lark_perm_requests WHERE canonical = ?`, canonical); err != nil {
				log.Printf("lark perm: expire %s: %v", canonical, err)
			}
			return nil
		}
		return &rec
	}
	s.larkPerm.mu.Lock()
	defer s.larkPerm.mu.Unlock()
	rec, ok := s.larkPerm.mem[canonical]
	if !ok || rec.AppliedAt < cutoff {
		delete(s.larkPerm.mem, canonical)
		return nil
	}
	return &rec
}

func (s *Server) saveLarkPermApplied(canonical string, rec larkPermApplied) {
	if canonical == "" {
		return
	}
	cutoff := time.Now().Add(-larkPermAppliedTTL).Unix()
	if s.sup != nil && s.sup.db != nil {
		if _, err := s.sup.db.Exec(
			`INSERT INTO lark_perm_requests(canonical, perm, remark, applied_at) VALUES(?, ?, ?, ?)
			 ON CONFLICT(canonical) DO UPDATE SET perm=excluded.perm, remark=excluded.remark, applied_at=excluded.applied_at`,
			canonical, rec.Perm, rec.Remark, rec.AppliedAt,
		); err != nil {
			log.Printf("lark perm: save %s: %v", canonical, err)
			return
		}
		if _, err := s.sup.db.Exec(`DELETE FROM lark_perm_requests WHERE applied_at < ?`, cutoff); err != nil {
			log.Printf("lark perm: prune expired: %v", err)
		}
		if _, err := s.sup.db.Exec(
			`DELETE FROM lark_perm_requests WHERE canonical NOT IN (
				SELECT canonical FROM lark_perm_requests ORDER BY applied_at DESC LIMIT ?
			)`, maxLarkPermStored,
		); err != nil {
			log.Printf("lark perm: prune overflow: %v", err)
		}
		return
	}
	s.larkPerm.mu.Lock()
	defer s.larkPerm.mu.Unlock()
	if s.larkPerm.mem == nil {
		s.larkPerm.mem = make(map[string]larkPermApplied)
	}
	for k, v := range s.larkPerm.mem {
		if v.AppliedAt < cutoff {
			delete(s.larkPerm.mem, k)
		}
	}
	s.larkPerm.mem[canonical] = rec
}

func (s *Server) clearLarkPermApplied(canonical string) {
	if canonical == "" {
		return
	}
	if s.sup != nil && s.sup.db != nil {
		if _, err := s.sup.db.Exec(`DELETE FROM lark_perm_requests WHERE canonical = ?`, canonical); err != nil {
			log.Printf("lark perm: clear %s: %v", canonical, err)
		}
		return
	}
	s.larkPerm.mu.Lock()
	defer s.larkPerm.mu.Unlock()
	delete(s.larkPerm.mem, canonical)
}
