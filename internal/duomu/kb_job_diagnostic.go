package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

const (
	kbJobDiagnosticPrefix    = "kb1:"
	kbJobErrorGeneric        = "generation_failed"
	kbJobErrorTimeout        = "timeout"
	kbJobErrorMachineOffline = "machine_offline"
	kbJobErrorInvalidJSON    = "invalid_json"
	kbJobErrorInvalidResult  = "invalid_result"
	kbJobErrorModelAbsent    = "model_not_found"
	kbJobErrorNetwork        = "network_error"
	kbJobErrorProjectFields  = "project_refresh_invalid_fields"
	kbJobErrorProjectSummary = "project_refresh_empty_summary"
)

var (
	errKBProjectRefreshFields       = errors.New("project refresh has invalid fields")
	errKBProjectRefreshEmptySummary = errors.New("project refresh summary is empty")
)

// kbInvalidResult marks a response that violates a lane's output contract.
type kbInvalidResult struct{ error }

func (e kbInvalidResult) Unwrap() error { return e.error }

type kbModelResponseError struct {
	error
	details smallModelResponseDetails
}

func (e kbModelResponseError) Unwrap() error { return e.error }

type kbJobDiagnostic struct {
	Code       string                     `json:"last_error_code,omitempty"`
	At         int64                      `json:"last_error_at,omitempty"`
	HTTPStatus int                        `json:"last_error_http_status,omitempty"`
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
	}
	return d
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
	if d.Response == nil {
		return base
	}
	details, err := json.Marshal(d.Response)
	if err != nil {
		log.Printf("knowledge-base: encode response diagnostic: %v", err)
		return base
	}
	return base + ":" + string(details)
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
		case kbJobErrorGeneric, kbJobErrorTimeout, kbJobErrorMachineOffline, kbJobErrorInvalidJSON, kbJobErrorInvalidResult, kbJobErrorNetwork,
			kbJobErrorProjectFields, kbJobErrorProjectSummary:
		default:
			return legacy
		}
	} else if status < 400 || status > 599 || code != kbJobHTTPError(status, code == kbJobErrorModelAbsent) {
		return legacy
	}
	d := kbJobDiagnostic{Code: code, At: at, HTTPStatus: status}
	if len(parts) == 4 {
		var details smallModelResponseDetails
		if err := json.Unmarshal([]byte(parts[3]), &details); err != nil {
			log.Printf("knowledge-base: invalid stored response diagnostic")
			return d
		}
		d.Response = &details
	}
	return d
}
