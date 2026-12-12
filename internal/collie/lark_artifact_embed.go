package collie

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxLarkEmbeddedSheets = 8

type larkEmbeddedSheetRef struct {
	token, sheetID, blockID, cellRange string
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
			refs = append(refs, larkEmbeddedSheetRef{objectToken, sheetID, blockID, cellRange})
		case xml.EndElement:
			if len(blocks) > 0 {
				blocks = blocks[:len(blocks)-1]
			}
		}
	}
}

var errInvalidLarkEmbeddedSheet = errors.New("invalid embedded sheet reference")

func (s *Server) addLarkEmbeddedSheets(ctx context.Context, parentRef larkArtifactRef, parent larkArtifactReadResult) (larkArtifactReadResult, error) {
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
		if s.ext != nil && !s.larkArtifactsEnabled() {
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
		child, err := s.readLarkSheet(ctx, childRef, childRef.share.URL, embedded.token)
		if err != nil {
			return larkArtifactReadResult{}, err
		}
		if s.ext != nil && !s.larkArtifactsEnabled() {
			return larkArtifactReadResult{}, larkReadError(http.StatusNotFound, "飞书链接产物不可用")
		}
		child.Location.BlockID = embedded.blockID
		child.Parent = &larkArtifactReadParent{ArtifactID: parentRef.id, ShareID: parentRef.share.ID,
			URL: parentRef.share.URL, BlockID: embedded.blockID}
		parent.EmbeddedSheets = append(parent.EmbeddedSheets, child)
	}
	return parent, nil
}
