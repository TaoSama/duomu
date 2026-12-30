package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	maxLarkArtifactOutput = 1 << 20
	maxLarkSheetChars     = 100000
	maxLarkTableMetaReads = 12
	larkTableMetaTimeout  = 4 * time.Second
)

var larkArtifactBlockID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,160}$`)
var larkArtifactA1Range = regexp.MustCompile(`^\$?[A-Za-z]{1,3}\$?[0-9]{1,7}(?::\$?[A-Za-z]{1,3}\$?[0-9]{1,7})?$`)
var larkArtifactHTTPStatus = regexp.MustCompile(`\b(?:http(?:/[0-9.]+)?|status(?:[ _-]?code)?)\s*[:=]?\s*(401|403|404|429)\b`)
var larkXMLTitleRe = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title>`)
var larkXMLTagRe = regexp.MustCompile(`<[^>]+>`)
var larkXMLTableIDRe = regexp.MustCompile(`<table\b[^>]*?\bid="([A-Za-z0-9_-]{1,160})"`)

func larkXMLTitle(content string) string {
	m := larkXMLTitleRe.FindStringSubmatch(content)
	if len(m) < 2 {
		return ""
	}
	plain := html.UnescapeString(larkXMLTagRe.ReplaceAllString(m[1], ""))
	return strings.TrimSpace(plain)
}

type larkArtifactReadResult struct {
	ArtifactID     string                   `json:"artifact"`
	ShareID        string                   `json:"share"`
	Kind           string                   `json:"kind"`
	URL            string                   `json:"url"`
	BrowserURL     string                   `json:"browser_url"`
	AppURL         string                   `json:"app_url"`
	DesktopAppURL  string                   `json:"desktop_app_url"`
	Title          string                   `json:"title,omitempty"`
	Format         string                   `json:"format"`
	DocumentID     string                   `json:"document_id,omitempty"` // a docx, for its owner and last change
	Content        string                   `json:"content"`
	RevisionID     int64                    `json:"revision_id,omitempty"`
	Location       larkArtifactReadLocation `json:"location"`
	RowIndices     []int                    `json:"row_indices,omitempty"`
	ColIndices     []string                 `json:"col_indices,omitempty"`
	Truncated      bool                     `json:"truncated,omitempty"`
	HTMLBlocks     map[string]string        `json:"html_blocks,omitempty"`
	TableMeta      map[string]larkTableMeta `json:"table_meta,omitempty"`
	EmbeddedSheets []larkArtifactReadResult `json:"embedded_sheets,omitempty"`
	Sheets         []larkSheetTab           `json:"sheets,omitempty"`
	SheetStyle     *larkSheetStyle          `json:"sheet_style,omitempty"`
	Parent         *larkArtifactReadParent  `json:"parent,omitempty"`
}

// larkTableMeta carries Feishu table header flags that docs +fetch XML omits
// (notably header_column, which gives the first column a light-grey header fill).
type larkTableMeta struct {
	HeaderRow    bool `json:"header_row,omitempty"`
	HeaderColumn bool `json:"header_column,omitempty"`
}

type larkArtifactReadParent struct {
	ArtifactID string `json:"artifact"`
	ShareID    string `json:"share"`
	URL        string `json:"url"`
	BlockID    string `json:"block_id,omitempty"`
}

type larkArtifactReadLocation struct {
	BlockID        string `json:"block_id,omitempty"`
	SheetID        string `json:"sheet_id,omitempty"`
	SheetTitle     string `json:"sheet_title,omitempty"`
	RequestedRange string `json:"requested_range,omitempty"`
	ActualRange    string `json:"actual_range,omitempty"`
}

type larkArtifactReadError struct {
	status int
	text   string
}

func (e *larkArtifactReadError) Error() string { return e.text }

func larkReadError(status int, text string) error {
	return &larkArtifactReadError{status: status, text: text}
}

type larkCommandRunner func(context.Context, []string) ([]byte, error)

type larkCLIError struct {
	Type    string          `json:"type"`
	Subtype string          `json:"subtype"`
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Hint    string          `json:"hint"`
}

type larkCLIEnvelope struct {
	OK       bool            `json:"ok"`
	Identity string          `json:"identity"`
	Data     json.RawMessage `json:"data"`
	Error    *larkCLIError   `json:"error"`
}

func (s *Server) larkArtifactCommand(ctx context.Context, args ...string) (json.RawMessage, error) {
	args = append(args, "--as", "user", "--format", "json")
	raw, runErr := s.runLarkArtifactCommand(ctx, args)
	if len(raw) > maxLarkArtifactOutput {
		return nil, larkReadError(http.StatusRequestEntityTooLarge, "飞书返回内容过大，请缩小分享范围后重试")
	}
	return decodeLarkEnvelope(raw, runErr)
}

// decodeLarkEnvelope checks one lark-cli JSON answer: it must succeed under
// the independent user OAuth and carry data.
func decodeLarkEnvelope(raw []byte, runErr error) (json.RawMessage, error) {
	var out larkCLIEnvelope
	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil {
		if runErr != nil {
			var readErr *larkArtifactReadError
			if errors.As(runErr, &readErr) {
				return nil, readErr
			}
			if errEnv, ok := parseLarkStderrEnvelope(runErr); ok {
				return nil, classifyLarkFailureEnvelope(errEnv)
			}
			return nil, larkReadError(http.StatusBadGateway, "飞书内容读取暂时不可用")
		}
		return nil, larkReadError(http.StatusBadGateway, "飞书读取工具返回了无法识别的结果")
	}
	// The connector's web login is only the feature gate, never a permission
	// source. Duomu's master/paired browser belongs to the hub owner; the
	// independent CLI user OAuth below is the sole document ACL principal.
	// An explicitly different identity is not the user OAuth principal. When
	// the CLI omits identity on a failure envelope, classify the actual error
	// below instead of turning every 403/404/rate limit into an auth prompt.
	if out.Identity != "" && out.Identity != "user" {
		return nil, larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再读取")
	}
	if !out.OK || out.Error != nil {
		if out.Error == nil && runErr != nil {
			if errEnv, ok := parseLarkStderrEnvelope(runErr); ok {
				return nil, classifyLarkFailureEnvelope(errEnv)
			}
		}
		return nil, classifyLarkArtifactCLIError(out)
	}
	// Successful payloads must still come from the independent user OAuth.
	if out.Identity != "user" {
		return nil, larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再读取")
	}
	if runErr != nil {
		return nil, larkReadError(http.StatusBadGateway, "飞书内容读取未完成")
	}
	if len(out.Data) == 0 || !json.Valid(out.Data) {
		return nil, larkReadError(http.StatusBadGateway, "飞书读取结果不完整")
	}
	return out.Data, nil
}

func classifyLarkFailureEnvelope(out larkCLIEnvelope) error {
	if out.Identity != "" && out.Identity != "user" {
		return larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再读取")
	}
	return classifyLarkArtifactCLIError(out)
}

func parseLarkStderrEnvelope(runErr error) (larkCLIEnvelope, bool) {
	var execErr *larkCLIExecError
	if !errors.As(runErr, &execErr) {
		return larkCLIEnvelope{}, false
	}
	return parseLarkErrorEnvelope(execErr.stderr)
}

// parseLarkErrorEnvelope extracts a structured lark-cli failure envelope from
// stderr (which may also carry non-JSON warnings around the JSON object). It
// never returns a successful payload.
func parseLarkErrorEnvelope(raw []byte) (larkCLIEnvelope, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return larkCLIEnvelope{}, false
	}
	const maxCandidates = 64
	for offset, tries := 0, 0; offset < len(trimmed) && tries < maxCandidates; tries++ {
		rel := bytes.IndexByte(trimmed[offset:], '{')
		if rel < 0 {
			return larkCLIEnvelope{}, false
		}
		start := offset + rel
		dec := json.NewDecoder(bytes.NewReader(trimmed[start:]))
		dec.UseNumber()
		var probe struct {
			OK       *bool         `json:"ok"`
			Identity string        `json:"identity"`
			Error    *larkCLIError `json:"error"`
		}
		if err := dec.Decode(&probe); err == nil && (probe.Error != nil || (probe.OK != nil && !*probe.OK)) {
			ok := false
			if probe.OK != nil {
				ok = *probe.OK
			}
			return larkCLIEnvelope{OK: ok, Identity: probe.Identity, Error: probe.Error}, true
		}
		offset = start + 1
	}
	return larkCLIEnvelope{}, false
}

func classifyLarkArtifactCLIError(out larkCLIEnvelope) error {
	detail, structured, code, hint := "", "", "", ""
	if out.Error != nil {
		detail = strings.ToLower(strings.Join([]string{out.Error.Type, out.Error.Subtype, out.Error.Message}, " "))
		structured = strings.ToLower(out.Error.Type + " " + out.Error.Subtype)
		code = strings.Trim(strings.TrimSpace(string(out.Error.Code)), `"`)
		hint = strings.ToLower(out.Error.Hint)
	}
	spaced := strings.NewReplacer("_", " ", "-", " ").Replace(detail)
	structuredSpaced := strings.NewReplacer("_", " ", "-", " ").Replace(structured)
	httpStatus := larkArtifactDeclaredHTTPStatus(spaced)
	switch {
	case code == "99991672" || code == "99991679" ||
		strings.Contains(detail, "scope") || strings.Contains(detail, "app_scope_not_applied"):
		return larkReadError(http.StatusConflict, "飞书用户授权缺少读取范围，请重新授权")
	case code == "99991400" || strings.Contains(detail, "rate_limit") || strings.Contains(spaced, "rate limit") ||
		strings.Contains(detail, "too many") || strings.Contains(spaced, "requests too frequent") || httpStatus == "429":
		return larkReadError(http.StatusServiceUnavailable, "飞书读取请求较多，请稍后重试")
	case (out.Error != nil && strings.EqualFold(out.Error.Type, "auth")) || httpStatus == "401" ||
		code == "99991663" || code == "99991664" || code == "99991668" || code == "99991677":
		return larkReadError(http.StatusConflict, "飞书用户授权已失效，请重新授权")
	case out.Error != nil && strings.EqualFold(out.Error.Type, "config"):
		return larkReadError(http.StatusServiceUnavailable, "飞书读取配置异常，请检查飞书登录状态后重试")
	case code == "131006" || code == "3380004" || code == "1770032" || code == "1254302" || code == "1061004" ||
		strings.Contains(detail, "permission") || strings.Contains(detail, "forbidden") || strings.Contains(detail, "131006") ||
		strings.Contains(spaced, "access denied") || strings.Contains(spaced, "no access") || httpStatus == "403":
		return larkReadError(http.StatusForbidden, "当前飞书用户无权读取此内容")
	case code == "131013" || code == "131005" || code == "1770002" || code == "3380002" || code == "40400" ||
		larkArtifactObjectTokenInvalid(spaced) || strings.Contains(hint, "resource token is invalid"):
		// Object parameters such as spreadsheet_token invalid must not fall
		// through the broad "token invalid" OAuth marker below.
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case strings.Contains(structured, "not_found"), strings.Contains(structuredSpaced, "not found"), httpStatus == "404":
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case larkArtifactAuthError(spaced):
		return larkReadError(http.StatusConflict, "飞书用户授权已失效，请重新授权")
	case larkArtifactObjectMissing(detail, spaced):
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case (out.Error != nil && strings.EqualFold(out.Error.Type, "network")) ||
		strings.Contains(spaced, "timeout") || strings.Contains(spaced, "timed out"):
		return larkReadError(http.StatusServiceUnavailable, "飞书内容读取超时，请稍后重试")
	default:
		return larkReadError(http.StatusBadGateway, "飞书内容读取失败")
	}
}

func larkArtifactDeclaredHTTPStatus(spaced string) string {
	match := larkArtifactHTTPStatus.FindStringSubmatch(spaced)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

func larkArtifactObjectTokenInvalid(spaced string) bool {
	for _, object := range []string{"node", "obj", "spreadsheet", "sheet", "doc", "file", "app"} {
		name := object + " token"
		if strings.Contains(spaced, "invalid "+name) || strings.Contains(spaced, name+" invalid") {
			return true
		}
	}
	return strings.Contains(spaced, "invalid document id")
}

func larkArtifactObjectMissing(detail, spaced string) bool {
	if strings.Contains(detail, "not_found") || strings.Contains(spaced, "not found") || strings.Contains(spaced, "not exist") {
		return true
	}
	return larkArtifactObjectTokenInvalid(spaced)
}

func larkArtifactAuthError(spaced string) bool {
	for _, marker := range []string{
		"access token", "refresh token", "user token", "tenant token",
		"token expired", "expired token", "invalid token", "token invalid",
		"unauthorized", "authentication", "not logged in", "login required", "please login", "login",
	} {
		if strings.Contains(spaced, marker) {
			return true
		}
	}
	return false
}

func (s *Server) readLarkArtifact(ctx context.Context, ref larkArtifactRef) (larkArtifactReadResult, error) {
	if ref.kind == "wiki" {
		return s.readLarkWikiArtifact(ctx, ref)
	}
	switch ref.kind {
	case "docx":
		return s.readLarkDocument(ctx, ref, ref.share.URL, ref.token, "")
	case "sheet":
		result, err := s.readLarkSheet(ctx, ref, ref.share.URL, ref.token)
		return s.addLarkSheetStyle(ctx, ref.share.URL, result, err)
	default:
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "此类飞书链接暂不支持内容点读")
	}
}

func (s *Server) readLarkWikiArtifact(ctx context.Context, ref larkArtifactRef) (larkArtifactReadResult, error) {
	data, err := s.larkArtifactCommand(ctx, "wiki", "+node-get", "--node-token", ref.share.URL)
	if err != nil {
		return larkArtifactReadResult{}, err
	}
	var payload struct {
		larkWikiNode
		Node *larkWikiNode `json:"node"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "知识库节点读取结果不完整")
	}
	node := payload.Node
	if node == nil {
		node = &payload.larkWikiNode
	}
	if node.NodeToken != "" && node.NodeToken != ref.token || !larkObjectToken.MatchString(node.ObjectToken) {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "知识库返回了不一致的节点")
	}
	u, _ := url.Parse(ref.share.URL)
	switch node.ObjectType {
	case "docx":
		u.Path = "/docx/" + node.ObjectToken
		return s.readLarkDocument(ctx, ref, u.String(), node.ObjectToken, node.Title)
	case "sheet":
		u.Path = "/sheets/" + node.ObjectToken
		result, err := s.readLarkSheet(ctx, ref, u.String(), node.ObjectToken)
		return s.addLarkSheetStyle(ctx, u.String(), result, err)
	default:
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "此知识库节点类型暂不支持内容点读")
	}
}

type larkWikiNode struct {
	NodeToken   string `json:"node_token"`
	ObjectToken string `json:"obj_token"`
	ObjectType  string `json:"obj_type"`
	Title       string `json:"title"`
}

func (s *Server) readLarkDocument(ctx context.Context, ref larkArtifactRef, docURL, token, fallbackTitle string) (larkArtifactReadResult, error) {
	u, err := url.Parse(docURL)
	if err != nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "文档分享链接无效")
	}
	location := larkArtifactReadLocation{BlockID: u.Fragment}
	docTarget := docURL
	if u.Fragment != "" && !strings.HasPrefix(u.Fragment, "share-") {
		if !larkArtifactBlockID.MatchString(u.Fragment) {
			return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "文档定位锚点无效")
		}
		u.Fragment = ""
		docTarget = u.String()
	}
	args := []string{"docs", "+fetch", "--doc", docTarget, "--doc-format", "xml", "--detail", "with-ids"}
	if location.BlockID != "" && !strings.HasPrefix(location.BlockID, "share-") {
		args = append(args, "--scope", "section", "--start-block-id", location.BlockID)
	}
	data, err := s.larkArtifactCommand(ctx, args...)
	if err != nil {
		return larkArtifactReadResult{}, err
	}
	var payload larkDocumentPayload
	if json.Unmarshal(data, &payload) != nil || payload.Document.DocumentID == "" {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "文档正文读取结果不完整")
	}
	if payload.Document.DocumentID != token {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "飞书返回了不一致的文档")
	}
	title := larkXMLTitle(payload.Document.Content)
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	result := larkArtifactReadResult{
		ArtifactID: ref.id, ShareID: ref.share.ID, Kind: "docx", URL: ref.share.URL,
		BrowserURL: ref.share.BrowserURL, AppURL: ref.share.AppURL, DesktopAppURL: ref.share.DesktopAppURL,
		Title: title, Format: "xml", Content: payload.Document.Content, RevisionID: payload.Document.RevisionID,
		Location: location, DocumentID: token,
	}
	remaining := maxLarkHTMLBlocksSize
	for ref, resource := range payload.Document.References.HTML {
		if !larkArtifactBlockID.MatchString(ref) || resource.Data == "" || len(resource.Data) > remaining {
			continue
		}
		ensureMap(&result.HTMLBlocks)
		result.HTMLBlocks[ref] = resource.Data
		remaining -= len(resource.Data)
	}
	s.larkMedia.grantFor(larkReaderPrincipal(ctx), payload.Document.Content)
	s.larkMedia.grantKeys("doc:" + token)
	result.TableMeta = s.readLarkTableMeta(ctx, token, payload.Document.Content)
	return s.addLarkEmbeddedSheets(ctx, ref, result)
}

// readLarkTableMeta best-effort inspects Docx table block properties so tables
// with header_column=true (or header_row=true without <thead>) preserve their
// grey header cell fill. Any failure or older node silently degrades.
func (s *Server) readLarkTableMeta(ctx context.Context, docToken, content string) map[string]larkTableMeta {
	matches := larkXMLTableIDRe.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 || !larkObjectToken.MatchString(docToken) {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, m := range matches {
		id := m[1]
		if !seen[id] && len(ids) < maxLarkTableMetaReads {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	subCtx, cancel := context.WithTimeout(ctx, larkTableMetaTimeout)
	defer cancel()
	var mu sync.Mutex
	var out map[string]larkTableMeta
	larkEach(ids, func(tableID string) {
		path := fmt.Sprintf("/open-apis/docx/v1/documents/%s/blocks/%s", docToken, tableID)
		data, err := s.larkLookupRead(subCtx, "api", "GET", path)
		if err != nil {
			return
		}
		var payload struct {
			Block struct {
				Table struct {
					Property struct {
						HeaderRow    bool `json:"header_row"`
						HeaderColumn bool `json:"header_column"`
					} `json:"property"`
				} `json:"table"`
			} `json:"block"`
		}
		if json.Unmarshal(data, &payload) != nil {
			return
		}
		prop := payload.Block.Table.Property
		if !prop.HeaderRow && !prop.HeaderColumn {
			return
		}
		mu.Lock()
		ensureMap(&out)
		out[tableID] = larkTableMeta{HeaderRow: prop.HeaderRow, HeaderColumn: prop.HeaderColumn}
		mu.Unlock()
	})
	return out
}

type larkWorkbookSheet struct {
	SheetID      string `json:"sheet_id"`
	Title        string `json:"title"`
	SheetName    string `json:"sheet_name"`
	ResourceType string `json:"resource_type"`
	Hidden       bool   `json:"is_hidden"`
}

// larkSheetTab is one visible worksheet of a workbook, for the reader's
// sheet switcher.
type larkSheetTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (s *Server) readLarkSheet(ctx context.Context, ref larkArtifactRef, sheetURL, token string) (larkArtifactReadResult, error) {
	u, err := url.Parse(sheetURL)
	if err != nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "表格分享链接无效")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "表格分享位置无效")
	}
	requestedSheet, requestedRange := query.Get("sheet"), query.Get("range")
	if requestedRange != "" && !larkArtifactA1Range.MatchString(requestedRange) {
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "表格单元格范围无效")
	}
	data, err := s.larkArtifactCommand(ctx, "sheets", "+workbook-info", "--url", sheetURL)
	if err != nil {
		return larkArtifactReadResult{}, err
	}
	var workbook struct {
		SpreadsheetToken string              `json:"spreadsheet_token"`
		Title            string              `json:"title"`
		Sheets           []larkWorkbookSheet `json:"sheets"`
	}
	if json.Unmarshal(data, &workbook) != nil || workbook.SpreadsheetToken != "" && workbook.SpreadsheetToken != token {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "飞书返回了不一致的工作簿")
	}
	var selected *larkWorkbookSheet
	for i := range workbook.Sheets {
		candidate := &workbook.Sheets[i]
		if requestedSheet != "" {
			if candidate.SheetID == requestedSheet {
				selected = candidate
				break
			}
			continue
		}
		if candidate.ResourceType == "" || candidate.ResourceType == "sheet" {
			selected = candidate
			break
		}
	}
	if selected == nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusNotFound, "找不到分享位置对应的工作表")
	}
	if selected.ResourceType != "" && selected.ResourceType != "sheet" {
		return larkArtifactReadResult{}, larkReadError(http.StatusUnprocessableEntity, "分享位置不是电子表格工作表")
	}
	args := []string{"sheets", "+csv-get", "--url", sheetURL, "--sheet-id", selected.SheetID,
		"--max-chars", fmt.Sprint(maxLarkSheetChars)}
	if requestedRange != "" {
		args = append(args, "--range", requestedRange)
	}
	data, err = s.larkArtifactCommand(ctx, args...)
	if err != nil {
		return larkArtifactReadResult{}, err
	}
	var cells struct {
		SpreadsheetToken string   `json:"spreadsheet_token"`
		SheetID          string   `json:"sheet_id"`
		AnnotatedCSV     string   `json:"annotated_csv"`
		ActualRange      string   `json:"actual_range"`
		RowIndices       []int    `json:"row_indices"`
		ColIndices       []string `json:"col_indices"`
		HasMore          bool     `json:"has_more"`
		Truncated        bool     `json:"truncated"`
	}
	if json.Unmarshal(data, &cells) != nil || cells.SpreadsheetToken != "" && cells.SpreadsheetToken != token ||
		cells.SheetID != "" && cells.SheetID != selected.SheetID {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "飞书返回了不一致的表格内容")
	}
	title := selected.Title
	if title == "" {
		title = selected.SheetName
	}
	var tabs []larkSheetTab
	for _, sheet := range workbook.Sheets {
		if (sheet.ResourceType == "" || sheet.ResourceType == "sheet") && (!sheet.Hidden || sheet.SheetID == selected.SheetID) &&
			larkObjectToken.MatchString(sheet.SheetID) {
			name := sheet.Title
			if name == "" {
				name = sheet.SheetName
			}
			tabs = append(tabs, larkSheetTab{ID: sheet.SheetID, Title: name})
		}
	}
	return larkArtifactReadResult{
		Sheets:     tabs,
		ArtifactID: ref.id, ShareID: ref.share.ID, Kind: "sheet", URL: ref.share.URL, Title: workbook.Title,
		BrowserURL: ref.share.BrowserURL, AppURL: ref.share.AppURL, DesktopAppURL: ref.share.DesktopAppURL,
		Format: "csv", Content: cells.AnnotatedCSV, RowIndices: cells.RowIndices, ColIndices: cells.ColIndices,
		Truncated: cells.HasMore || cells.Truncated,
		Location: larkArtifactReadLocation{SheetID: selected.SheetID, SheetTitle: title,
			RequestedRange: requestedRange, ActualRange: cells.ActualRange},
	}, nil
}
