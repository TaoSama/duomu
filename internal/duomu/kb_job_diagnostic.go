package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"

	"modernc.org/sqlite"
)

const (
	kbJobDiagnosticPrefix    = "kb1:"
	kbJobErrorGeneric        = "generation_failed"
	kbJobErrorStorage        = "storage_failed"
	kbJobErrorTimeout        = "timeout"
	kbJobErrorMachineOffline = "machine_offline"
	kbJobErrorInvalidJSON    = "invalid_json"
	kbJobErrorInvalidResult  = "invalid_result"
	kbJobErrorModelAbsent    = "model_not_found"
	kbJobErrorNetwork        = "network_error"
	kbJobErrorProjectFields  = "project_refresh_invalid_fields"
	kbJobErrorProjectSummary = "project_refresh_empty_summary"

	kbStorageReasonMaxLen = 160
	kbSQLiteCodeError     = 1  // SQLITE_ERROR
	kbSQLiteCodePerm      = 3  // SQLITE_PERM
	kbSQLiteCodeBusy      = 5  // SQLITE_BUSY
	kbSQLiteCodeLocked    = 6  // SQLITE_LOCKED
	kbSQLiteCodeReadOnly  = 8  // SQLITE_READONLY
	kbSQLiteCodeIOErr     = 10 // SQLITE_IOERR
	kbSQLiteCodeCorrupt   = 11 // SQLITE_CORRUPT
	kbSQLiteCodeFull      = 13 // SQLITE_FULL
	kbSQLiteCodeCantOpen  = 14 // SQLITE_CANTOPEN
	kbSQLiteCodeConstraint = 19 // SQLITE_CONSTRAINT
	kbSQLiteCodeMismatch  = 20 // SQLITE_MISMATCH
	kbSQLiteCodeNotADB    = 26 // SQLITE_NOTADB
)

var (
	errKBProjectRefreshFields       = errors.New("project refresh has invalid fields")
	errKBProjectRefreshEmptySummary = errors.New("project refresh summary is empty")
)

// kbInvalidResult marks a response that violates a lane's output contract.
type kbInvalidResult struct{ error }

func (e kbInvalidResult) Unwrap() error { return e.error }

// kbStorageError marks a local database, index, or filesystem failure rather
// than an upstream model generation failure.
type kbStorageError struct{ error }

func (e kbStorageError) Unwrap() error { return e.error }

type kbModelResponseError struct {
	error
	details smallModelResponseDetails
}

func (e kbModelResponseError) Unwrap() error { return e.error }

type kbJobDiagnostic struct {
	Code       string                     `json:"last_error_code,omitempty"`
	At         int64                      `json:"last_error_at,omitempty"`
	HTTPStatus int                        `json:"last_error_http_status,omitempty"`
	Reason     string                     `json:"last_error_reason,omitempty"`
	Response   *smallModelResponseDetails `json:"-"`
}

func kbJobFailure(cause error, at int64) kbJobDiagnostic {
	d := kbJobDiagnostic{Code: kbJobErrorGeneric, At: at}
	var replyErr kbModelResponseError
	if errors.As(cause, &replyErr) {
		d.Response = &replyErr.details
	}
	var resultErr kbInvalidResult
	var callErr *smallModelCallError
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		d.Code = kbJobErrorTimeout
	case errors.Is(cause, errKBInvalidJSON):
		d.Code = kbJobErrorInvalidJSON
	case errors.Is(cause, errKBProjectRefreshFields):
		d.Code = kbJobErrorProjectFields
	case errors.Is(cause, errKBProjectRefreshEmptySummary):
		d.Code = kbJobErrorProjectSummary
	case errors.As(cause, &resultErr):
		d.Code = kbJobErrorInvalidResult
	case errors.As(cause, &callErr):
		if callErr.httpStatus >= 400 && callErr.httpStatus <= 599 {
			d.HTTPStatus = callErr.httpStatus
			d.Code = kbJobHTTPError(callErr.httpStatus, callErr.failure == smallModelCallModelNotFound)
		} else {
			switch callErr.failure {
			case smallModelCallMachineOffline:
				d.Code = kbJobErrorMachineOffline
			case smallModelCallTimeout, smallModelCallUnattributedTimeout:
				d.Code = kbJobErrorTimeout
			case smallModelCallInvalidJSON:
				d.Code = kbJobErrorInvalidJSON
			case smallModelCallInvalidReply, smallModelCallTruncated:
				d.Code = kbJobErrorInvalidResult
			case smallModelCallNetwork:
				d.Code = kbJobErrorNetwork
			}
		}
	case errors.Is(cause, errKBCommitConflict):
		d.Code = kbJobErrorGeneric
	case isKBStorageError(cause):
		d.Code = kbJobErrorStorage
		d.Reason = sanitizeKBStorageReason(cause)
	}
	return d
}

func isKBStorageError(err error) bool {
	if err == nil {
		return false
	}
	var storageErr kbStorageError
	if errors.As(err, &storageErr) {
		return true
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		return true
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return true
	}
	return errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone)
}

func isKBNonRetryableStorageError(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		primary := se.Code() & 0xff
		return primary != kbSQLiteCodeBusy && primary != kbSQLiteCodeLocked
	}
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
		return errors.Is(err, fs.ErrPermission) ||
			errors.Is(err, syscall.EROFS) ||
			errors.Is(err, syscall.ENOSPC) ||
			errors.Is(err, syscall.ENOTDIR) ||
			errors.Is(err, syscall.EISDIR)
	}
	return false
}

// sanitizeKBStorageReason maps local SQLite/filesystem failures to fixed,
// privacy-safe labels by error code, only retaining strict schema identifiers
// for missing-column/missing-table errors so raw error prose, paths, trigger
// RAISE messages, or archived text can never leak into logs or last_error.
func sanitizeKBStorageReason(cause error) string {
	var se *sqlite.Error
	if errors.As(cause, &se) {
		code := se.Code()
		primary := code & 0xff
		if primary == kbSQLiteCodeError {
			if schemaDetail := parseSQLiteMissingSchema(se.Error()); schemaDetail != "" {
				return fmt.Sprintf("sqlite(%d): %s", code, schemaDetail)
			}
		}
		if label := sqliteSafeErrorLabel(primary); label != "" {
			return fmt.Sprintf("sqlite(%d): %s", code, label)
		}
		return fmt.Sprintf("sqlite(%d)", code)
	}
	var pathErr *fs.PathError
	if errors.As(cause, &pathErr) {
		return sanitizeKBFSReason(pathErr.Op, pathErr.Err)
	}
	var linkErr *os.LinkError
	if errors.As(cause, &linkErr) {
		return sanitizeKBFSReason(linkErr.Op, linkErr.Err)
	}
	if errors.Is(cause, sql.ErrConnDone) {
		return "sql: connection_closed"
	}
	if errors.Is(cause, sql.ErrTxDone) {
		return "sql: transaction_closed"
	}
	return "local_storage_failed"
}

func sqliteSafeErrorLabel(primary int) string {
	switch primary {
	case kbSQLiteCodeError:
		return "sql_error"
	case kbSQLiteCodePerm:
		return "permission_denied"
	case kbSQLiteCodeBusy:
		return "database_busy"
	case kbSQLiteCodeLocked:
		return "database_locked"
	case kbSQLiteCodeReadOnly:
		return "readonly_database"
	case kbSQLiteCodeIOErr:
		return "io_error"
	case kbSQLiteCodeCorrupt:
		return "database_corrupt"
	case kbSQLiteCodeFull:
		return "database_full"
	case kbSQLiteCodeCantOpen:
		return "cannot_open"
	case kbSQLiteCodeConstraint:
		return "constraint_failed"
	case kbSQLiteCodeMismatch:
		return "datatype_mismatch"
	case kbSQLiteCodeNotADB:
		return "not_a_database"
	default:
		return ""
	}
}

func stripSQLiteCodeSuffix(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasSuffix(s, ")") {
		i := strings.LastIndex(s, " (")
		if i < 0 {
			break
		}
		inner := s[i+2 : len(s)-1]
		if inner == "" {
			break
		}
		isCode := true
		for j := 0; j < len(inner); j++ {
			c := inner[j]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || c == '_') {
				isCode = false
				break
			}
		}
		if !isCode {
			break
		}
		s = strings.TrimSpace(s[:i])
	}
	return s
}

func isSQLiteIdent(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func isSQLiteQualifiedIdent(s string) bool {
	if left, right, ok := strings.Cut(s, "."); ok {
		return isSQLiteIdent(left) && isSQLiteIdent(right)
	}
	return isSQLiteIdent(s)
}

func parseSQLiteMissingSchema(raw string) string {
	msg := stripSQLiteCodeSuffix(raw)
	msg = strings.TrimPrefix(msg, "SQL logic error: ")
	if rest, ok := strings.CutPrefix(msg, "table "); ok {
		if tbl, col, ok := strings.Cut(rest, " has no column named "); ok {
			if isSQLiteIdent(tbl) && isSQLiteIdent(col) {
				return "missing column " + tbl + "." + col
			}
		}
	}
	if col, ok := strings.CutPrefix(msg, "no such column: "); ok {
		if isSQLiteQualifiedIdent(col) {
			return "missing column " + col
		}
	}
	if tbl, ok := strings.CutPrefix(msg, "no such table: "); ok {
		if isSQLiteIdent(tbl) {
			return "missing table " + tbl
		}
	}
	return ""
}

func sanitizeKBFSReason(op string, err error) string {
	safeOp := "io"
	switch op {
	case "open", "read", "write", "stat", "lstat", "mkdir", "remove", "rename", "sync", "close", "create", "link", "unlink":
		safeOp = op
	}
	kind := "io_error"
	switch {
	case errors.Is(err, fs.ErrPermission):
		kind = "permission_denied"
	case errors.Is(err, fs.ErrNotExist):
		kind = "not_exist"
	case errors.Is(err, fs.ErrExist):
		kind = "already_exists"
	case errors.Is(err, syscall.ENOSPC):
		kind = "no_space"
	case errors.Is(err, syscall.EROFS):
		kind = "read_only_fs"
	case errors.Is(err, syscall.ENOTDIR):
		kind = "not_a_directory"
	case errors.Is(err, syscall.EISDIR):
		kind = "is_a_directory"
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		kind = "too_many_open_files"
	}
	return fmt.Sprintf("fs(%s): %s", safeOp, kind)
}

func sanitizeKBStorageText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), kbStorageReasonMaxLen))
	inSingleQuote := false
	lastSpace := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingleQuote {
			if c == '\'' {
				inSingleQuote = false
			}
			continue
		}
		if c == '\'' {
			inSingleQuote = true
			if b.Len()+3 <= kbStorageReasonMaxLen {
				b.WriteString("'?'")
				lastSpace = false
			}
			continue
		}
		// Keep printable ASCII only, and exclude braces so stored reasons never
		// collide with the JSON response suffix or its cleanup triggers.
		if c < 0x20 || c > 0x7e || c == '{' || c == '}' {
			if !lastSpace && b.Len() < kbStorageReasonMaxLen {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if c == ' ' {
			if !lastSpace && b.Len() < kbStorageReasonMaxLen {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if b.Len() >= kbStorageReasonMaxLen {
			break
		}
		b.WriteByte(c)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func kbJobHTTPError(status int, modelNotFound bool) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusTooManyRequests:
		return "rate_limited"
	}
	if modelNotFound {
		return kbJobErrorModelAbsent
	}
	if status == http.StatusNotFound {
		return "upstream_not_found"
	}
	return "upstream_http_error"
}

// The failure time precedes the category so queries can select the latest
// failure without using the job timestamp, which also changes on claim.
func (d kbJobDiagnostic) encode() string {
	if d.Code == "" {
		return ""
	}
	base := fmt.Sprintf("%s%d:%s:%d", kbJobDiagnosticPrefix, d.At, d.Code, d.HTTPStatus)
	if d.Response != nil {
		details, err := json.Marshal(d.Response)
		if err != nil {
			log.Printf("knowledge-base: encode response diagnostic: %v", err)
			return base
		}
		return base + ":" + string(details)
	}
	if d.Code == kbJobErrorStorage {
		if reason := sanitizeKBStorageText(d.Reason); reason != "" {
			return base + ":" + reason
		}
	}
	return base
}

func decodeKBJobDiagnostic(value string) kbJobDiagnostic {
	if value == "" {
		return kbJobDiagnostic{}
	}
	legacy := kbJobDiagnostic{Code: kbJobErrorGeneric}
	encoded, hasPrefix := strings.CutPrefix(value, kbJobDiagnosticPrefix)
	parts := strings.SplitN(encoded, ":", 4)
	if !hasPrefix || len(parts) < 3 {
		return legacy
	}
	at, timeErr := strconv.ParseInt(parts[0], 10, 64)
	status, statusErr := strconv.Atoi(parts[2])
	if timeErr != nil || at <= 0 || statusErr != nil {
		return legacy
	}
	code := parts[1]
	if status == 0 {
		switch code {
		case kbJobErrorGeneric, kbJobErrorStorage, kbJobErrorTimeout, kbJobErrorMachineOffline, kbJobErrorInvalidJSON, kbJobErrorInvalidResult, kbJobErrorNetwork,
			kbJobErrorProjectFields, kbJobErrorProjectSummary:
		default:
			return legacy
		}
	} else if status < 400 || status > 599 || code != kbJobHTTPError(status, code == kbJobErrorModelAbsent) {
		return legacy
	}
	d := kbJobDiagnostic{Code: code, At: at, HTTPStatus: status}
	if len(parts) == 4 {
		if code == kbJobErrorStorage && !strings.HasPrefix(parts[3], "{") {
			d.Reason = sanitizeKBStorageText(parts[3])
		} else {
			var details smallModelResponseDetails
			if err := json.Unmarshal([]byte(parts[3]), &details); err != nil {
				log.Printf("knowledge-base: invalid stored response diagnostic")
				return d
			}
			d.Response = &details
		}
	}
	return d
}
