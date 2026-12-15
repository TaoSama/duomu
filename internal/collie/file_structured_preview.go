package collie

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	structuredPreviewFileMax = 20 << 20  // 20 MiB max input file size
	archivePreviewMaxEntries = 500       // max archive entries returned
	tarDecompressMax         = 256 << 20 // gzip bomb guard on tar.gz decompression
	sheetPreviewMaxSheets    = 20        // max worksheets parsed in .xlsx
	sheetPreviewMaxRows      = 500       // max rows per worksheet / CSV
	sheetPreviewMaxCols      = 50        // max columns per worksheet / CSV
	docPreviewMaxBytes       = 1 << 20   // 1 MiB extracted text for .docx / .pptx
	xmlEntryReadMax          = 32 << 20  // zip-bomb guard on small Office metadata XML
	sharedStringsMaxBytes    = 64 << 20  // streaming cap on xl/sharedStrings.xml
	xmlEntryStreamMax        = 64 << 20  // streaming cap on Office XML entries (xlsx sheets / docx document)
)

type structuredPreview struct {
	Kind            string                `json:"kind"` // "sheet" | "archive" | "docx" | "pptx"
	Format          string                `json:"format,omitempty"`
	Total           int                   `json:"total,omitempty"`
	TotalSheets     int                   `json:"total_sheets,omitempty"`
	TotalSlides     int                   `json:"total_slides,omitempty"`
	SheetsTruncated bool                  `json:"sheets_truncated,omitempty"`
	Truncated       bool                  `json:"truncated,omitempty"`
	Sheets          []structuredSheet     `json:"sheets,omitempty"`
	Entries         []structuredArchive   `json:"entries,omitempty"`
	Blocks          []structuredDocBlock  `json:"blocks,omitempty"`
	Slides          []structuredSlide     `json:"slides,omitempty"`
}

type structuredSheet struct {
	Name      string     `json:"name"`
	Rows      [][]string `json:"rows"`
	TotalRows int        `json:"total_rows"`
	TotalCols int        `json:"total_cols"`
	Truncated bool       `json:"truncated,omitempty"`
}

type structuredArchive struct {
	Path       string `json:"path"`
	Dir        bool   `json:"dir,omitempty"`
	Size       int64  `json:"size"`
	Compressed int64  `json:"compressed,omitempty"`
	ModTime    string `json:"mod_time,omitempty"`
}

type structuredDocBlock struct {
	Type  string     `json:"type"` // "heading" | "paragraph" | "table"
	Level int        `json:"level,omitempty"`
	Text  string     `json:"text,omitempty"`
	Rows  [][]string `json:"rows,omitempty"`
}

type structuredSlide struct {
	Index int      `json:"index"`
	Lines []string `json:"lines"`
}

var (
	errStructuredTooLarge    = errors.New("文件超过 20 MB，暂不支持在线结构化预览，请下载原件查看")
	errStructuredUnsupported = errors.New("该文件格式暂不支持结构化预览，请下载原件查看")
)

func structuredKindForName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".tar"):
		return "tar"
	case strings.HasSuffix(lower, ".zip"):
		return "zip"
	case strings.HasSuffix(lower, ".xlsx"):
		return "xlsx"
	case strings.HasSuffix(lower, ".csv"):
		return "csv"
	case strings.HasSuffix(lower, ".tsv"):
		return "tsv"
	case strings.HasSuffix(lower, ".docx"):
		return "docx"
	case strings.HasSuffix(lower, ".pptx"):
		return "pptx"
	}
	return ""
}

func serveStructuredPreview(w http.ResponseWriter, f *os.File, mem []byte, size int64, name string) {
	if size > structuredPreviewFileMax {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": errStructuredTooLarge.Error()})
		return
	}
	kind := structuredKindForName(name)
	if kind == "" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": errStructuredUnsupported.Error()})
		return
	}
	var ra io.ReaderAt
	var data []byte
	if f != nil {
		ra = f
	} else {
		data = mem
		ra = bytes.NewReader(mem)
	}
	res, err := parseStructuredPreview(kind, name, ra, data, size, f)
	if err != nil {
		if errors.Is(err, errStructuredTooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("X-File-Kind", "structured")
	w.Header().Set("X-File-Size", strconv.FormatInt(size, 10))
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, res)
}

func parseStructuredPreview(format, name string, ra io.ReaderAt, mem []byte, size int64, f *os.File) (*structuredPreview, error) {
	openStream := func() (io.Reader, error) {
		if f != nil {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			return io.LimitReader(f, structuredPreviewFileMax), nil
		}
		return bytes.NewReader(mem), nil
	}
	switch format {
	case "zip":
		return parseZipPreview(ra, size)
	case "tar":
		r, err := openStream()
		if err != nil {
			return nil, errStructuredUnsupported
		}
		return parseTarPreview(r, "tar")
	case "tar.gz":
		r, err := openStream()
		if err != nil {
			return nil, errStructuredUnsupported
		}
		return parseTarGzPreview(r, tarDecompressMax)
	case "csv", "tsv":
		r, err := openStream()
		if err != nil {
			return nil, errStructuredUnsupported
		}
		return parseCSVPreview(r, format, path.Base(strings.ReplaceAll(name, "\\", "/")))
	case "xlsx":
		return parseXLSXPreview(ra, size)
	case "docx":
		return parseDOCXPreview(ra, size)
	case "pptx":
		return parsePPTXPreview(ra, size)
	default:
		return nil, errStructuredUnsupported
	}
}

func parseZipPreview(ra io.ReaderAt, size int64) (*structuredPreview, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, errStructuredUnsupported
	}
	out := &structuredPreview{Kind: "archive", Format: "zip", Total: len(zr.File)}
	files := slices.Clone(zr.File)
	slices.SortFunc(files, func(a, b *zip.File) int { return strings.Compare(a.Name, b.Name) })
	limit := min(len(files), archivePreviewMaxEntries)
	out.Truncated = len(files) > archivePreviewMaxEntries
	out.Entries = make([]structuredArchive, 0, limit)
	for _, zf := range files[:limit] {
		mod := ""
		if !zf.Modified.IsZero() {
			mod = zf.Modified.UTC().Format(time.RFC3339)
		}
		out.Entries = append(out.Entries, structuredArchive{
			Path:       zf.Name,
			Dir:        zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/"),
			Size:       int64(zf.UncompressedSize64),
			Compressed: int64(zf.CompressedSize64),
			ModTime:    mod,
		})
	}
	return out, nil
}

func parseTarGzPreview(r io.Reader, decompressLimit int64) (*structuredPreview, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, errStructuredUnsupported
	}
	defer gz.Close()
	lr := &io.LimitedReader{R: gz, N: decompressLimit}
	out, err := parseTarPreview(lr, "tar.gz")
	if err != nil {
		return nil, err
	}
	if lr.N == 0 {
		out.Truncated = true
	}
	return out, nil
}

func parseTarPreview(r io.Reader, format string) (*structuredPreview, error) {
	tr := tar.NewReader(r)
	out := &structuredPreview{Kind: "archive", Format: format}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if out.Total == 0 {
				return nil, errStructuredUnsupported
			}
			break
		}
		out.Total++
		if len(out.Entries) < archivePreviewMaxEntries {
			mod := ""
			if !hdr.ModTime.IsZero() {
				mod = hdr.ModTime.UTC().Format(time.RFC3339)
			}
			out.Entries = append(out.Entries, structuredArchive{
				Path:    hdr.Name,
				Dir:     hdr.Typeflag == tar.TypeDir || strings.HasSuffix(hdr.Name, "/"),
				Size:    hdr.Size,
				ModTime: mod,
			})
		} else {
			out.Truncated = true
		}
	}
	slices.SortFunc(out.Entries, func(a, b structuredArchive) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func parseCSVPreview(r io.Reader, format, title string) (*structuredPreview, error) {
	raw, err := io.ReadAll(io.LimitReader(r, structuredPreviewFileMax))
	if err != nil || isBinaryBytes(raw) {
		return nil, errStructuredUnsupported
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	cr := csv.NewReader(bytes.NewReader(raw))
	if format == "tsv" {
		cr.Comma = '\t'
	}
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	sheet := structuredSheet{Name: title}
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			if sheet.TotalRows == 0 {
				return nil, errStructuredUnsupported
			}
			break
		}
		sheet.TotalRows++
		if len(rec) > sheet.TotalCols {
			sheet.TotalCols = len(rec)
		}
		if len(sheet.Rows) < sheetPreviewMaxRows {
			if len(rec) > sheetPreviewMaxCols {
				rec = rec[:sheetPreviewMaxCols]
				sheet.Truncated = true
			}
			sheet.Rows = append(sheet.Rows, rec)
		} else {
			sheet.Truncated = true
		}
	}
	if sheet.TotalCols > sheetPreviewMaxCols {
		sheet.Truncated = true
	}
	return &structuredPreview{
		Kind:        "sheet",
		Format:      format,
		TotalSheets: 1,
		Truncated:   sheet.Truncated,
		Sheets:      []structuredSheet{sheet},
	}, nil
}

func openZipEntry(zr *zip.Reader, name string) (io.ReadCloser, error) {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(name, "\\", "/")), "/")
	for _, zf := range zr.File {
		if strings.EqualFold(strings.TrimPrefix(path.Clean(strings.ReplaceAll(zf.Name, "\\", "/")), "/"), clean) {
			return zf.Open()
		}
	}
	return nil, os.ErrNotExist
}

func readZipXML(zr *zip.Reader, name string) ([]byte, error) {
	rc, err := openZipEntry(zr, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, xmlEntryReadMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > xmlEntryReadMax {
		return nil, errStructuredTooLarge
	}
	return b, nil
}

func trimUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func colRefToIndex(ref string) int {
	idx := 0
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c >= 'A' && c <= 'Z' {
			idx = idx*26 + int(c-'A'+1)
		} else if c >= 'a' && c <= 'z' {
			idx = idx*26 + int(c-'a'+1)
		} else {
			break
		}
	}
	return idx - 1
}

func parseXLSXSharedStrings(zr *zip.Reader) ([]string, error) {
	rc, err := openZipEntry(zr, "xl/sharedStrings.xml")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer rc.Close()
	lr := &io.LimitedReader{R: rc, N: sharedStringsMaxBytes + 1}
	dec := xml.NewDecoder(lr)
	var out []string
	type siElem struct {
		T string `xml:"t"`
		R []struct {
			T string `xml:"t"`
		} `xml:"r"`
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if lr.N == 0 {
				return nil, errStructuredTooLarge
			}
			return nil, errStructuredUnsupported
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "si" {
			continue
		}
		var si siElem
		if err := dec.DecodeElement(&si, &se); err != nil {
			if lr.N == 0 {
				return nil, errStructuredTooLarge
			}
			return nil, errStructuredUnsupported
		}
		if len(si.R) > 0 {
			var b strings.Builder
			for _, run := range si.R {
				b.WriteString(run.T)
			}
			out = append(out, b.String())
		} else {
			out = append(out, si.T)
		}
	}
	if lr.N == 0 {
		return nil, errStructuredTooLarge
	}
	return out, nil
}

func parseXLSXPreview(ra io.ReaderAt, size int64) (*structuredPreview, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, errStructuredUnsupported
	}
	type sheetTarget struct {
		name string
		path string
	}
	var targets []sheetTarget

	// Map workbook r:id -> worksheet path from xl/_rels/workbook.xml.rels.
	rels := map[string]string{}
	if rawRels, err := readZipXML(zr, "xl/_rels/workbook.xml.rels"); err == nil {
		var parsed struct {
			Rel []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if xml.Unmarshal(rawRels, &parsed) == nil {
			for _, rel := range parsed.Rel {
				t := strings.TrimPrefix(rel.Target, "/")
				if !strings.HasPrefix(strings.ToLower(t), "xl/") {
					t = path.Join("xl", t)
				}
				rels[rel.ID] = t
			}
		}
	}
	if rawWB, err := readZipXML(zr, "xl/workbook.xml"); err == nil {
		dec := xml.NewDecoder(bytes.NewReader(rawWB))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "sheet" {
				continue
			}
			var sname, rid string
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "name":
					sname = a.Value
				case "id":
					rid = a.Value
				}
			}
			if p := rels[rid]; p != "" {
				targets = append(targets, sheetTarget{name: sname, path: p})
			}
		}
	}
	if len(targets) == 0 {
		for _, zf := range zr.File {
			lower := strings.ToLower(zf.Name)
			if strings.HasPrefix(lower, "xl/worksheets/sheet") && strings.HasSuffix(lower, ".xml") {
				targets = append(targets, sheetTarget{name: strings.TrimSuffix(path.Base(zf.Name), ".xml"), path: zf.Name})
			}
		}
		slices.SortFunc(targets, func(a, b sheetTarget) int { return strings.Compare(a.path, b.path) })
	}
	if len(targets) == 0 {
		return nil, errStructuredUnsupported
	}

	shared, err := parseXLSXSharedStrings(zr)
	if err != nil {
		return nil, err
	}
	out := &structuredPreview{
		Kind:            "sheet",
		Format:          "xlsx",
		TotalSheets:     len(targets),
		SheetsTruncated: len(targets) > sheetPreviewMaxSheets,
	}
	if len(targets) > sheetPreviewMaxSheets {
		targets = targets[:sheetPreviewMaxSheets]
		out.Truncated = true
	}

	var lastErr error
	for idx, target := range targets {
		rc, err := openZipEntry(zr, target.path)
		if err != nil {
			lastErr = err
			continue
		}
		sheet, err := parseXLSXWorksheet(rc, shared, target.name)
		rc.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if sheet.Name == "" {
			sheet.Name = fmt.Sprintf("Sheet%d", idx+1)
		}
		if sheet.Truncated {
			out.Truncated = true
		}
		out.Sheets = append(out.Sheets, sheet)
	}
	if len(out.Sheets) == 0 {
		if errors.Is(lastErr, errStructuredTooLarge) {
			return nil, errStructuredTooLarge
		}
		return nil, errStructuredUnsupported
	}
	return out, nil
}

func parseXLSXWorksheet(rc io.Reader, shared []string, name string) (structuredSheet, error) {
	type xlsxRow struct {
		Cells []struct {
			Ref string `xml:"r,attr"`
			T   string `xml:"t,attr"`
			V   string `xml:"v"`
			IS  struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"is"`
		} `xml:"c"`
	}
	lr := &io.LimitedReader{R: rc, N: xmlEntryStreamMax}
	dec := xml.NewDecoder(lr)
	sheet := structuredSheet{Name: name}
	inSheetData := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if len(sheet.Rows) > 0 {
				sheet.Truncated = true
				break
			}
			if lr.N == 0 {
				return sheet, errStructuredTooLarge
			}
			return sheet, errStructuredUnsupported
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "sheetData" {
				inSheetData = true
				continue
			}
			if !inSheetData || t.Name.Local != "row" {
				continue
			}
			if len(sheet.Rows) >= sheetPreviewMaxRows {
				sheet.Truncated = true
				sheet.TotalRows++
				if err := dec.Skip(); err != nil {
					return sheet, nil
				}
				continue
			}
			var row xlsxRow
			if err := dec.DecodeElement(&row, &t); err != nil {
				if len(sheet.Rows) > 0 {
					sheet.Truncated = true
					return sheet, nil
				}
				return sheet, errStructuredUnsupported
			}
			sheet.TotalRows++
			vals := []string{}
			nextCol := 0
			for _, c := range row.Cells {
				col := colRefToIndex(c.Ref)
				if col < 0 {
					col = nextCol
				}
				nextCol = col + 1
				if col+1 > sheet.TotalCols {
					sheet.TotalCols = col + 1
				}
				if col >= sheetPreviewMaxCols {
					sheet.Truncated = true
					continue
				}
				for len(vals) <= col {
					vals = append(vals, "")
				}
				switch c.T {
				case "s":
					if idx, err := strconv.Atoi(strings.TrimSpace(c.V)); err == nil && idx >= 0 && idx < len(shared) {
						vals[col] = shared[idx]
					}
				case "inlineStr":
					if len(c.IS.R) > 0 {
						var b strings.Builder
						for _, run := range c.IS.R {
							b.WriteString(run.T)
						}
						vals[col] = b.String()
					} else {
						vals[col] = c.IS.T
					}
				case "b":
					if strings.TrimSpace(c.V) == "1" {
						vals[col] = "TRUE"
					} else {
						vals[col] = "FALSE"
					}
				default:
					vals[col] = c.V
				}
			}
			sheet.Rows = append(sheet.Rows, vals)
		case xml.EndElement:
			if t.Name.Local == "sheetData" {
				return sheet, nil
			}
		}
	}
	if sheet.TotalCols > sheetPreviewMaxCols || lr.N == 0 {
		sheet.Truncated = true
	}
	return sheet, nil
}

func parseDOCXPreview(ra io.ReaderAt, size int64) (*structuredPreview, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, errStructuredUnsupported
	}
	rc, err := openZipEntry(zr, "word/document.xml")
	if err != nil {
		return nil, errStructuredUnsupported
	}
	defer rc.Close()
	return parseDOCXDocumentXML(rc, xmlEntryStreamMax), nil
}

func parseDOCXDocumentXML(rc io.Reader, streamLimit int64) *structuredPreview {
	out := &structuredPreview{Kind: "docx", Format: "docx"}
	lr := &io.LimitedReader{R: rc, N: streamLimit}
	dec := xml.NewDecoder(lr)
	used := 0
	var inBody bool
	var inTable, inRow, inCell, inPara bool
	var tableRows [][]string
	var curRow []string
	var cellBuf strings.Builder
	var paraBuf strings.Builder
	var headingLevel int

	headingRe := regexp.MustCompile(`(?i)^(?:heading|标题)\s*([1-6])$`)
	appendBytes := func(s string) string {
		if used >= docPreviewMaxBytes {
			out.Truncated = true
			return ""
		}
		if used+len(s) > docPreviewMaxBytes {
			out.Truncated = true
			rem := docPreviewMaxBytes - used
			used = docPreviewMaxBytes
			return trimUTF8(s, rem)
		}
		used += len(s)
		return s
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if lr.N == 0 {
				out.Truncated = true
			}
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "body":
				inBody = true
			case "tbl":
				if inBody {
					inTable = true
					tableRows = nil
				}
			case "tr":
				if inTable {
					inRow = true
					curRow = nil
				}
			case "tc":
				if inRow {
					inCell = true
					cellBuf.Reset()
				}
			case "p":
				if inBody && !inTable {
					inPara = true
					paraBuf.Reset()
					headingLevel = 0
				}
			case "pStyle":
				if inPara {
					for _, a := range t.Attr {
						if a.Name.Local == "val" {
							if m := headingRe.FindStringSubmatch(strings.TrimSpace(a.Value)); m != nil {
								headingLevel, _ = strconv.Atoi(m[1])
							}
						}
					}
				}
			case "t":
				var s string
				if dec.DecodeElement(&s, &t) == nil && s != "" {
					chunk := appendBytes(s)
					if inCell {
						cellBuf.WriteString(chunk)
					} else if inPara {
						paraBuf.WriteString(chunk)
					}
				}
			case "tab":
				if inCell {
					cellBuf.WriteByte('\t')
				} else if inPara {
					paraBuf.WriteByte('\t')
				}
			case "br", "cr":
				if inCell {
					cellBuf.WriteByte('\n')
				} else if inPara {
					paraBuf.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "body":
				inBody = false
			case "p":
				if inCell && cellBuf.Len() > 0 {
					cellBuf.WriteByte('\n')
				} else if inPara {
					inPara = false
					text := strings.TrimSpace(paraBuf.String())
					if text != "" {
						if headingLevel > 0 {
							out.Blocks = append(out.Blocks, structuredDocBlock{Type: "heading", Level: headingLevel, Text: text})
						} else {
							out.Blocks = append(out.Blocks, structuredDocBlock{Type: "paragraph", Text: text})
						}
					}
				}
			case "tc":
				if inCell {
					inCell = false
					curRow = append(curRow, strings.TrimSpace(cellBuf.String()))
				}
			case "tr":
				if inRow {
					inRow = false
					if len(curRow) > 0 {
						tableRows = append(tableRows, curRow)
					}
				}
			case "tbl":
				if inTable {
					inTable = false
					if len(tableRows) > 0 {
						out.Blocks = append(out.Blocks, structuredDocBlock{Type: "table", Rows: tableRows})
					}
				}
			}
		}
		if out.Truncated && !inPara && !inTable {
			break
		}
	}
	if lr.N == 0 {
		out.Truncated = true
	}
	return out
}

var pptSlideRe = regexp.MustCompile(`(?i)^ppt/slides/slide(\d+)\.xml$`)

func parsePPTXPreview(ra io.ReaderAt, size int64) (*structuredPreview, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, errStructuredUnsupported
	}
	type slideFile struct {
		num  int
		path string
	}
	var slides []slideFile
	for _, zf := range zr.File {
		if m := pptSlideRe.FindStringSubmatch(zf.Name); m != nil {
			n, _ := strconv.Atoi(m[1])
			slides = append(slides, slideFile{num: n, path: zf.Name})
		}
	}
	if len(slides) == 0 {
		return nil, errStructuredUnsupported
	}
	slices.SortFunc(slides, func(a, b slideFile) int { return a.num - b.num })
	out := &structuredPreview{Kind: "pptx", Format: "pptx", TotalSlides: len(slides)}
	used := 0
	for _, sf := range slides {
		if used >= docPreviewMaxBytes {
			out.Truncated = true
			break
		}
		raw, err := readZipXML(zr, sf.path)
		if err != nil {
			continue
		}
		dec := xml.NewDecoder(bytes.NewReader(raw))
		var lines []string
		var lineBuf strings.Builder
		inP := false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "p":
					inP = true
					lineBuf.Reset()
				case "t":
					if inP {
						var s string
						if dec.DecodeElement(&s, &t) == nil && s != "" {
							if used+len(s) > docPreviewMaxBytes {
								out.Truncated = true
								rem := docPreviewMaxBytes - used
								if rem > 0 {
									lineBuf.WriteString(trimUTF8(s, rem))
								}
								used = docPreviewMaxBytes
							} else {
								used += len(s)
								lineBuf.WriteString(s)
							}
						}
					}
				case "br":
					if inP {
						lineBuf.WriteByte('\n')
					}
				}
			case xml.EndElement:
				if t.Name.Local == "p" && inP {
					inP = false
					if txt := strings.TrimSpace(lineBuf.String()); txt != "" {
						lines = append(lines, txt)
					}
				}
			}
			if used >= docPreviewMaxBytes {
				break
			}
		}
		out.Slides = append(out.Slides, structuredSlide{Index: sf.num, Lines: lines})
	}
	return out, nil
}
