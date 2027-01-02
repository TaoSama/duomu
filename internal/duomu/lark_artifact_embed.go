package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
)

const maxLarkEmbeddedSheets = 8

type larkEmbeddedSheetRef struct {
	token, sheetID, blockID, cellRange string
	inline                             bool
}

func parseLarkEmbeddedSheets(content string) ([]larkEmbeddedSheetRef, error) {
	decoder := xml.NewDecoder(strings.NewReader(content))
	var blocks []string
	var refs []larkEmbeddedSheetRef
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return refs, nil
		}
		if err != nil {
			return nil, err
		}
		switch node := token.(type) {
		case xml.StartElement:
			attrs := map[string]string{}
			for _, attr := range node.Attr {
				attrs[attr.Name.Local] = attr.Value
			}
			blockID := attrs["id"]
			if blockID == "" && len(blocks) > 0 {
				blockID = blocks[len(blocks)-1]
			}
			blocks = append(blocks, blockID)
			if node.Name.Local != "sheet" && !(node.Name.Local == "cite" && attrs["file-type"] == "sheets") {
				continue
			}
			objectToken := attrs["token"]
			if objectToken == "" && attrs["type"] == "blank" {
				continue
			}
			sheetID, cellRange := attrs["sheet-id"], attrs["range"]
			if cellRange == "" {
				cellRange = attrs["cell"]
			}
			if !larkObjectToken.MatchString(objectToken) || sheetID != "" && !larkObjectToken.MatchString(sheetID) ||
				blockID != "" && !larkArtifactBlockID.MatchString(blockID) || cellRange != "" && !larkArtifactA1Range.MatchString(cellRange) {
				return nil, errInvalidLarkEmbeddedSheet
			}
			refs = append(refs, larkEmbeddedSheetRef{objectToken, sheetID, blockID, cellRange, node.Name.Local == "sheet"})
		case xml.EndElement:
			if len(blocks) > 0 {
				blocks = blocks[:len(blocks)-1]
			}
		}
	}
}

var errInvalidLarkEmbeddedSheet = errors.New("invalid embedded sheet reference")

func (s *Server) addLarkEmbeddedSheets(ctx context.Context, parentRef larkArtifactRef, parent larkArtifactReadResult) (larkArtifactReadResult, error) {
	extHost := s.currentExt()
	refs, err := parseLarkEmbeddedSheets(parent.Content)
	if err != nil {
		return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "文档内嵌表格引用无法解析")
	}
	if len(refs) > maxLarkEmbeddedSheets {
		return larkArtifactReadResult{}, larkReadError(http.StatusRequestEntityTooLarge, "文档内嵌表格过多，请按章节分段读取")
	}
	parentURL, _ := url.Parse(parentRef.share.URL)
	parentQuery, _ := url.ParseQuery(parentURL.RawQuery)
	for _, embedded := range refs {
		// A mid-read disable must not start another authorized-document child.
		if extHost != nil && !s.larkArtifactsEnabled() {
			return larkArtifactReadResult{}, larkReadError(http.StatusNotFound, "飞书链接产物不可用")
		}
		cellRange := embedded.cellRange
		parentRange, parentSheet := parentQuery.Get("range"), parentQuery.Get("sheet")
		if cellRange == "" && parentRange != "" && (parentSheet == embedded.sheetID || parentSheet == "" && len(refs) == 1) {
			cellRange = parentRange
		}
		childURL := *parentURL
		childURL.Path = "/sheets/" + embedded.token
		childURL.RawQuery, childURL.Fragment = "", ""
		query := url.Values{}
		if embedded.sheetID != "" {
			query.Set("sheet", embedded.sheetID)
		}
		if cellRange != "" {
			query.Set("range", cellRange)
		}
		childURL.RawQuery = query.Encode()
		childRef, ok := parseLarkArtifact(childURL.String())
		if !ok {
			return larkArtifactReadResult{}, larkReadError(http.StatusBadGateway, "文档内嵌表格引用无效")
		}
		childRef.groupRead = parentRef.groupRead
		child, err := s.readLarkSheet(ctx, childRef, childRef.share.URL, embedded.token)
		if err != nil {
			if ctx.Err() != nil {
				return larkArtifactReadResult{}, err
			}
			log.Printf("lark reader: embedded sheet: %v", err)
			continue
		}
		if extHost != nil && !s.larkArtifactsEnabled() {
			return larkArtifactReadResult{}, larkReadError(http.StatusNotFound, "飞书链接产物不可用")
		}
		if embedded.inline && !parentRef.groupRead {
			child.SheetStyle = s.readLarkSheetStyle(ctx, childRef.share.URL, child.Location.SheetID, child.Location.ActualRange, len(child.ColIndices), child.RowIndices)
		}
		child.Location.BlockID = embedded.blockID
		child.Parent = &larkArtifactReadParent{ArtifactID: parentRef.id, ShareID: parentRef.share.ID,
			URL: parentRef.share.URL, BlockID: embedded.blockID}
		parent.EmbeddedSheets = append(parent.EmbeddedSheets, child)
	}
	return parent, nil
}

// lark-cli exports HTML5 blocks as sidecar files beneath its working
// directory. Resolve them where the command ran, before returning over yamux.
const maxLarkHTMLBlocksSize = 500_000

type larkHTMLBlockResource struct {
	Data string `json:"data,omitempty"`
	Path string `json:"path,omitempty"`
}

type larkDocumentPayload struct {
	HasMore   bool `json:"has_more,omitempty"`
	Truncated bool `json:"truncated,omitempty"`
	Document  struct {
		HasMore    bool   `json:"has_more,omitempty"`
		Truncated  bool   `json:"truncated,omitempty"`
		DocumentID string `json:"document_id"`
		RevisionID int64  `json:"revision_id"`
		Content    string `json:"content"`
		References struct {
			HTML map[string]larkHTMLBlockResource `json:"html5-block"`
		} `json:"reference_map"`
	} `json:"document"`
}

func resolveLarkHTMLSidecars(raw []byte, dir string) ([]byte, error) {
	var envelope struct {
		OK       bool                `json:"ok"`
		Identity string              `json:"identity"`
		Data     larkDocumentPayload `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || !envelope.OK || envelope.Identity != "user" {
		return raw, nil
	}
	resources := envelope.Data.Document.References.HTML
	if len(resources) == 0 {
		return raw, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	remaining := maxLarkHTMLBlocksSize
	for _, ref := range slices.Sorted(maps.Keys(resources)) {
		resource := resources[ref]
		if resource.Data != "" || remaining == 0 {
			continue
		}
		name := strings.TrimPrefix(resource.Path, "@")
		if !strings.HasPrefix(name, "doc-fetch-resources/") || path.Clean(name) != name || path.Ext(name) != ".html" {
			continue
		}
		info, err := root.Stat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > int64(remaining) {
			continue
		}
		body, err := root.ReadFile(name)
		if err != nil {
			log.Printf("lark reader: could not read HTML block: %v", err)
			continue
		}
		remaining -= len(body)
		resources[ref] = larkHTMLBlockResource{Data: string(body)}
	}
	// Only these document fields and resources are consumed by the reader.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(envelope); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
