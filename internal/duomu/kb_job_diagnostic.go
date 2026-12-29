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
	kbSQLiteCodeBusy      = 5 // SQLITE_BUSY
	kbSQLiteCodeLocked    = 6 // SQLITE_LOCKED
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
			case smallModelCallInvalidReply:
				d.Code = kbJobErrorInvalidResult
			case smallModelCallNetwork:
				d.Code = kbJobErrorNetwork
			}
		}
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

// sanitizeKBStorageReason produces a privacy-safe diagnostic summary for local
// SQLite/filesystem failures without leaking outer error wrappers, file paths,
// or archived text.
func sanitizeKBStorageReason(cause error) string {
	var se *sqlite.Error
	if errors.As(cause, &se) {
		code := se.Code()
		msg := strings.TrimSpace(se.Error())
		msg = strings.TrimSuffix(msg, fmt.Sprintf("(%d)", code))
		msg = sanitizeKBStorageText(msg)
		if msg == "" {
			return fmt.Sprintf("sqlite(%d)", code)
		}
		return sanitizeKBStorageText(fmt.Sprintf("sqlite(%d): %s", code, msg))
	}
	var pathErr *fs.PathError
	if errors.As(cause, &pathErr) {
		op := sanitizeKBStorageText(pathErr.Op)
		detail := ""
		if pathErr.Err != nil {
			detail = sanitizeKBStorageText(pathErr.Err.Error())
		}
		switch {
		case op != "" && detail != "":
			return sanitizeKBStorageText(fmt.Sprintf("fs(%s): %s", op, detail))
		case detail != "":
			return sanitizeKBStorageText("fs: " + detail)
		default:
			return "fs error"
		}
	}
	var linkErr *os.LinkError
	if errors.As(cause, &linkErr) {
		op := sanitizeKBStorageText(linkErr.Op)
		detail := ""
		if linkErr.Err != nil {
			detail = sanitizeKBStorageText(linkErr.Err.Error())
		}
		switch {
		case op != "" && detail != "":
			return sanitizeKBStorageText(fmt.Sprintf("fs(%s): %s", op, detail))
		case detail != "":
			return sanitizeKBStorageText("fs: " + detail)
		default:
			return "fs error"
		}
	}
	if errors.Is(cause, sql.ErrConnDone) {
		return "sql: connection closed"
	}
	if errors.Is(cause, sql.ErrTxDone) {
		return "sql: transaction closed"
	}
	return "local storage write failed"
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
