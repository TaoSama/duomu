package duomu

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (s *Server) kbGroupDocument(ctx context.Context, link string) (text kbGroupText, err error) {
	ref, ok := wholeLarkDocument(link)
	if !ok {
		return text, errors.New("not a document link")
	}
	node, err := s.groupDocumentNode(ctx, ref)
	if err != nil {
		return text, err
	}
	if ref.kind != "wiki" && ref.kind != node.ObjectType {
		return text, errors.New("mismatched document type")
	}
	ref.groupRead = true
	doc, err := s.readLarkResolvedNode(ctx, ref, node)
	if err != nil {
		return text, err
	}
	text.kind = doc.Kind
	var content strings.Builder
	if err := s.appendGroupArtifact(ctx, &text, &content, ref, node, doc); err != nil {
		return kbGroupText{}, err
	}
	// The ordinary reader derives the title from the raw XML. Do not let
	// fallback text from an omitted block reappear in the result header.
	if doc.Kind == "docx" && !strings.Contains(content.String(), doc.Title) {
		doc.Title = node.Title
	}
	text.Parts = kbGroupTextParts(doc.Title, ref.share.URL, content.String())
	return text, nil
}

// Collect identities and names together with the body. Every embedded resource
// contributes to the same policy decision as its parent.
func (s *Server) appendGroupArtifact(ctx context.Context, text *kbGroupText, content *strings.Builder, ref larkArtifactRef, node larkWikiNode, doc larkArtifactReadResult) error {
	if doc.Truncated || doc.Location.RequestedRange != "" || doc.URL != ref.share.URL || doc.Kind != ref.kind && ref.kind != "wiki" {
		return errors.New("partial or mismatched document")
	}
	if node.ObjectType != doc.Kind || doc.Kind == "docx" && doc.DocumentID != node.ObjectToken {
		return errors.New("document identity changed")
	}
	for _, token := range []string{node.NodeToken, node.ObjectToken} {
		if token != "" {
			text.IDs = append(text.IDs, kbGroupDocKeyPrefix+token)
		}
	}
	for _, name := range []string{node.Title, doc.Title, doc.Location.SheetTitle} {
		if name != "" {
			text.Names = append(text.Names, name)
		}
	}
	switch {
	case doc.Kind == "sheet" && doc.Format == "csv":
		if len(doc.EmbeddedSheets) > 0 || doc.Location.SheetID == "" {
			return errors.New("invalid worksheet")
		}
		found := false
		for _, tab := range doc.workbookTabs {
			name := strings.TrimSpace(orStr(tab.Title, tab.SheetName))
			if name == "" {
				return errors.New("incomplete worksheet name")
			}
			text.Names = append(text.Names, name)
			if tab.SheetName != "" && tab.SheetName != name {
				text.Names = append(text.Names, tab.SheetName)
			}
			if tab.SheetID == doc.Location.SheetID {
				if tab.Hidden || tab.ResourceType != "" && tab.ResourceType != "sheet" {
					return errors.New("unavailable worksheet")
				}
				found = true
			}
		}
		if len(doc.workbookTabs) > 1 {
			content.WriteString(kbGroupOmitted)
		}
		if !found {
			return errors.New("missing worksheet")
		}
		content.WriteString(doc.Content)
	case doc.Kind == "docx" && doc.Format == "xml":
		refs, err := parseLarkEmbeddedSheets(doc.Content)
		if err != nil || len(refs) != len(doc.EmbeddedSheets) {
			return errors.New("incomplete embedded sheets")
		}
		body, err := text.groupBlockText(doc, strings.Split(ref.canonical, "/")[2])
		if err != nil {
			return err
		}
		content.WriteString(body)
		for i, child := range doc.EmbeddedSheets {
			expected := refs[i]
			sub, ok := parseLarkArtifact(child.URL)
			if !ok || sub.kind != "sheet" || sub.token != expected.token || expected.cellRange != "" || expected.sheetID != "" && expected.sheetID != child.Location.SheetID {
				return errors.New("partial or mismatched embedded sheet")
			}
			fmt.Fprintf(content, "\n\n%s\n", child.Title)
			subnode, err := s.groupDocumentNode(ctx, sub)
			if err != nil {
				return err
			}
			if err := s.appendGroupArtifact(ctx, text, content, sub, subnode, child); err != nil {
				return err
			}
		}
	default:
		return errors.New("unsupported document format")
	}
	return nil
}

func (s *Server) groupDocumentNode(ctx context.Context, ref larkArtifactRef) (larkWikiNode, error) {
	raw, runErr := s.runLarkArtifactCommand(ctx, []string{"wiki", "+node-get", "--node-token", ref.canonical, "--as", "user", "--format", "json"})
	failure, failed := parseLarkErrorEnvelope(raw)
	if !failed && runErr != nil {
		failure, failed = parseLarkStderrEnvelope(runErr)
	}
	if failed && failure.Error != nil && failure.Error.code() == larkNotInWiki && ref.kind != "wiki" {
		return larkWikiNode{ObjectToken: ref.token, ObjectType: ref.kind}, nil
	}
	data, err := decodeLarkEnvelope(raw, runErr)
	if err != nil {
		return larkWikiNode{}, err
	}
	node, err := decodeLarkWikiNode(data)
	if err != nil {
		return larkWikiNode{}, err
	}
	if !larkObjectToken.MatchString(node.NodeToken) || !larkObjectToken.MatchString(node.ObjectToken) ||
		ref.kind == "wiki" && ref.token != node.NodeToken || ref.kind != "wiki" && ref.token != node.ObjectToken {
		return larkWikiNode{}, errors.New("unknown document identity")
	}
	return node, nil
}
