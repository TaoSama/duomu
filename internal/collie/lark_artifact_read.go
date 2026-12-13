package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	larkArtifactReadTimeout = 30 * time.Second
	maxLarkArtifactOutput   = 1 << 20
	maxLarkSheetChars       = 100000
)

var larkArtifactBlockID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,160}$`)
var larkArtifactA1Range = regexp.MustCompile(`^\$?[A-Za-z]{1,3}\$?[0-9]{1,7}(?::\$?[A-Za-z]{1,3}\$?[0-9]{1,7})?$`)
var larkArtifactHTTPStatus = regexp.MustCompile(`\b(?:http(?:/[0-9.]+)?|status(?:[ _-]?code)?)\s*[:=]?\s*(401|403|404|429)\b`)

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
	Content        string                   `json:"content"`
	RevisionID     int64                    `json:"revision_id,omitempty"`
	Location       larkArtifactReadLocation `json:"location"`
	RowIndices     []int                    `json:"row_indices,omitempty"`
	ColIndices     []string                 `json:"col_indices,omitempty"`
	Truncated      bool                     `json:"truncated,omitempty"`
	EmbeddedSheets []larkArtifactReadResult `json:"embedded_sheets,omitempty"`
	Parent         *larkArtifactReadParent  `json:"parent,omitempty"`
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

type larkCLIEnvelope struct {
	OK       bool            `json:"ok"`
	Identity string          `json:"identity"`
	Data     json.RawMessage `json:"data"`
	Error    *struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *Server) runLarkArtifactCommand(ctx context.Context, args []string) ([]byte, error) {
	if s.larkArtifactRun != nil {
		return s.larkArtifactRun(ctx, args)
	}
	bin := findBin("lark-cli", s.home)
	if bin == "" {
		return nil, larkReadError(http.StatusServiceUnavailable, "hub 尚未安装飞书用户授权读取工具")
	}
	if profile := strings.TrimSpace(os.Getenv("LARK_PROFILE")); profile != "" {
		args = append([]string{"--profile", profile}, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, larkArtifactReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	stdout := &larkArtifactCappedWriter{max: maxLarkArtifactOutput}
	stderr := &larkArtifactCappedWriter{max: 16 << 10, discard: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if stdout.exceeded {
		return nil, larkReadError(http.StatusRequestEntityTooLarge, "飞书返回内容过大，请缩小分享范围后重试")
	}
	if ctx.Err() != nil {
		return nil, larkReadError(http.StatusServiceUnavailable, "飞书内容读取超时，请稍后重试")
	}
	return stdout.Bytes(), err
}

type larkArtifactCappedWriter struct {
	buf      bytes.Buffer
	max      int
	exceeded bool
	discard  bool
}

func (w *larkArtifactCappedWriter) Write(p []byte) (int, error) {
	if len(p) > w.max-w.buf.Len() {
		w.exceeded = true
		if !w.discard {
			_, _ = w.buf.Write(p[:max(0, w.max-w.buf.Len())])
		}
		return len(p), nil
	}
	if !w.discard {
		_, _ = w.buf.Write(p)
	}
	return len(p), nil
}

func (w *larkArtifactCappedWriter) Bytes() []byte { return w.buf.Bytes() }

func (s *Server) larkArtifactCommand(ctx context.Context, args ...string) (json.RawMessage, error) {
	args = append(args, "--as", "user", "--format", "json")
	raw, runErr := s.runLarkArtifactCommand(ctx, args)
	if len(raw) > maxLarkArtifactOutput {
		return nil, larkReadError(http.StatusRequestEntityTooLarge, "飞书返回内容过大，请缩小分享范围后重试")
	}
	var out larkCLIEnvelope
	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil {
		if runErr != nil {
			var readErr *larkArtifactReadError
			if errors.As(runErr, &readErr) {
				return nil, readErr
			}
			return nil, larkReadError(http.StatusBadGateway, "飞书内容读取暂时不可用")
		}
		return nil, larkReadError(http.StatusBadGateway, "飞书读取工具返回了无法识别的结果")
	}
	// The connector's web login is only the feature gate, never a permission
	// source. Collie's master/paired browser belongs to the hub owner; the
	// independent CLI user OAuth below is the sole document ACL principal.
	// An explicitly different identity is not the user OAuth principal. When
	// the CLI omits identity on a failure envelope, classify the actual error
	// below instead of turning every 403/404/rate limit into an auth prompt.
	if out.Identity != "" && out.Identity != "user" {
		return nil, larkReadError(http.StatusConflict, "请使用飞书用户身份授权后再读取")
	}
	if !out.OK || out.Error != nil {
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

func classifyLarkArtifactCLIError(out larkCLIEnvelope) error {
	detail, structured := "", ""
	if out.Error != nil {
		detail = strings.ToLower(strings.Join([]string{out.Error.Type, out.Error.Subtype, out.Error.Message}, " "))
		structured = strings.ToLower(out.Error.Type + " " + out.Error.Subtype)
	}
	spaced := strings.NewReplacer("_", " ", "-", " ").Replace(detail)
	structuredSpaced := strings.NewReplacer("_", " ", "-", " ").Replace(structured)
	httpStatus := larkArtifactDeclaredHTTPStatus(spaced)
	switch {
	case strings.Contains(detail, "scope"), strings.Contains(detail, "app_scope_not_applied"):
		return larkReadError(http.StatusConflict, "飞书用户授权缺少读取范围，请重新授权")
	case strings.Contains(detail, "rate_limit"), strings.Contains(spaced, "rate limit"),
		strings.Contains(detail, "too many"), strings.Contains(spaced, "requests too frequent"), httpStatus == "429":
		return larkReadError(http.StatusServiceUnavailable, "飞书读取请求较多，请稍后重试")
	case (out.Error != nil && strings.EqualFold(out.Error.Type, "auth")) || httpStatus == "401":
		return larkReadError(http.StatusConflict, "飞书用户授权已失效，请重新授权")
	case strings.Contains(detail, "permission"), strings.Contains(detail, "forbidden"), strings.Contains(detail, "131006"), httpStatus == "403":
		return larkReadError(http.StatusForbidden, "当前飞书用户无权读取此内容")
	case larkArtifactObjectTokenInvalid(spaced):
		// Object parameters such as spreadsheet_token invalid must not fall
		// through the broad "token invalid" OAuth marker below.
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case strings.Contains(structured, "not_found"), strings.Contains(structuredSpaced, "not found"), httpStatus == "404":
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
	case larkArtifactAuthError(spaced):
		return larkReadError(http.StatusConflict, "飞书用户授权已失效，请重新授权")
	case larkArtifactObjectMissing(detail, spaced):
		return larkReadError(http.StatusNotFound, "飞书内容不存在或已删除")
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
		return s.readLarkDocument(ctx, ref, ref.share.URL, ref.token)
	case "sheet":
		return s.readLarkSheet(ctx, ref, ref.share.URL, ref.token)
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
		return s.readLarkDocument(ctx, ref, u.String(), node.ObjectToken)
	case "sheet":
		u.Path = "/sheets/" + node.ObjectToken
		return s.readLarkSheet(ctx, ref, u.String(), node.ObjectToken)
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

func (s *Server) readLarkDocument(ctx context.Context, ref larkArtifactRef, docURL, token string) (larkArtifactReadResult, error) {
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
	var payload struct {
		Document struct {
			DocumentID string `json:"document_id"`
			RevisionID int64  `json:"revision_id"`
			Content    string `json:"content"`
		} `json:"document"`
	}
	if json.Unmarshal(data, &payload) != nil || payload.Document.DocumentID == "" {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "文档正文读取结果不完整")
	}
	if payload.Document.DocumentID != token {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "飞书返回了不一致的文档")
	}
	result := larkArtifactReadResult{
		ArtifactID: ref.id, ShareID: ref.share.ID, Kind: "docx", URL: ref.share.URL,
		BrowserURL: ref.share.BrowserURL, AppURL: ref.share.AppURL, DesktopAppURL: ref.share.DesktopAppURL,
		Format: "xml", Content: payload.Document.Content, RevisionID: payload.Document.RevisionID,
		Location: location,
	}
	return s.addLarkEmbeddedSheets(ctx, ref, result)
}

type larkWorkbookSheet struct {
	SheetID      string `json:"sheet_id"`
	Title        string `json:"title"`
	SheetName    string `json:"sheet_name"`
	ResourceType string `json:"resource_type"`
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
	return larkArtifactReadResult{
		ArtifactID: ref.id, ShareID: ref.share.ID, Kind: "sheet", URL: ref.share.URL, Title: workbook.Title,
		BrowserURL: ref.share.BrowserURL, AppURL: ref.share.AppURL, DesktopAppURL: ref.share.DesktopAppURL,
		Format: "csv", Content: cells.AnnotatedCSV, RowIndices: cells.RowIndices, ColIndices: cells.ColIndices,
		Truncated: cells.HasMore || cells.Truncated,
		Location: larkArtifactReadLocation{SheetID: selected.SheetID, SheetTitle: title,
			RequestedRange: requestedRange, ActualRange: cells.ActualRange},
	}, nil
}
