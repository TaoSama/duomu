package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"
)

const (
	diagnosticsPath       = "/api/diagnostics"
	nodeDiagnosticsPath   = "/api/node/diagnostics"
	nodeDiagnosticsHeader = "X-Collie-Diagnostics"
	diagnosticsKey        = "diagnostics:"
)

type diagnosticReport struct {
	At     time.Time         `json:"at"`
	MS     int64             `json:"ms"`
	Checks []diagnosticCheck `json:"checks"`
}

func diagnosticReportKey(d Device) string {
	return machineReportKey(diagnosticsKey, d)
}

func normalizeDiagnosticCheck(check diagnosticCheck) diagnosticCheck {
	switch check.ID {
	case "proxy":
		if check.Sub == "Collie 进程的代理环境" {
			check.Sub = "Duomu 进程的代理环境"
		}
	case "heartbeat":
		if len(check.Evidence) > 0 {
			var cloned [][2]string
			for i, pair := range check.Evidence {
				if pair[0] == "方式" && pair[1] == "Collie 隧道往返" {
					if cloned == nil {
						cloned = slices.Clone(check.Evidence)
					}
					cloned[i][1] = "Duomu 隧道往返"
				}
			}
			if cloned != nil {
				check.Evidence = cloned
			}
		}
	}
	return check
}

func normalizeDiagnosticReport(report diagnosticReport) diagnosticReport {
	if len(report.Checks) == 0 {
		return report
	}
	checks := slices.Clone(report.Checks)
	for i := range checks {
		checks[i] = normalizeDiagnosticCheck(checks[i])
	}
	report.Checks = checks
	return report
}

func (s *Server) getDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	device, ok := s.machineReportDevice(r)
	if !ok {
		machineReportError(w, 404, "找不到这台电脑", "unknown_machine")
		return
	}
	var report diagnosticReport
	found, err := s.loadMachineReport(r.Context(), diagnosticReportKey(device), &report)
	if err == nil && !found {
		writeJSON(w, 200, nil)
		return
	}
	if err != nil {
		log.Printf("diagnostics: read report: %v", err)
		machineReportError(w, 500, "读不到上次自检结果", "")
		return
	}
	writeJSON(w, 200, normalizeDiagnosticReport(report))
}

func (s *Server) runDiagnostics(w http.ResponseWriter, r *http.Request) {
	device, ok := s.machineReportDevice(r)
	if !ok {
		machineReportError(w, 404, "找不到这台电脑", "unknown_machine")
		return
	}
	id := device.ID
	machine, err := s.herdr.machine(id)
	if err != nil {
		machineReportError(w, 409, "电脑离线，现在测不了", "offline")
		return
	}
	if _, running := s.diagnosticRuns.LoadOrStore(id, true); running {
		machineReportError(w, 409, "这台电脑正在自检", "running")
		return
	}
	defer s.diagnosticRuns.Delete(id)

	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), diagnosticLimit)
	defer cancel()
	heartbeat := diagnosticCheck{ID: "heartbeat", State: "ok", Value: "本机",
		Evidence: [][2]string{{"方式", "Hub 在这台电脑上运行"}}}
	var remote *json.Decoder
	have := version
	if id != "" {
		have = machine.Version
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+nodeDiagnosticsPath, nil)
		if err != nil {
			machineReportError(w, 500, "无法发起节点自检", "")
			return
		}
		resp, err := machine.client.Do(req)
		if err != nil {
			machineReportError(w, 502, "节点没有回应自检请求", "")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			machineReportError(w, 409, "这台电脑的 Duomu 还不会自检", "old_node")
			return
		}
		if resp.StatusCode != http.StatusOK {
			machineReportError(w, 502, "节点无法开始自检", "")
			return
		}
		heartbeat.Value = fmt.Sprintf("%d ms", time.Since(start).Milliseconds())
		heartbeat.Evidence = [][2]string{{"方式", "Duomu 隧道往返"}, {"最近一次", time.Now().Format(time.RFC3339)}}
		remote = json.NewDecoder(resp.Body)
	}

	send, err := machineReportFrames(w)
	if err != nil {
		log.Printf("diagnostics: start report: %v", err)
		return
	}
	report := diagnosticReport{At: start}
	progress := func(check diagnosticCheck) bool {
		check = normalizeDiagnosticCheck(check)
		report.Checks = append(report.Checks, check)
		return send(map[string]any{"progress": check}) == nil
	}
	fail := func(message string) {
		if err := send(map[string]string{"error": message}); err != nil && r.Context().Err() == nil {
			log.Printf("diagnostics: send error: %v", err)
		}
	}
	if !progress(heartbeat) || !progress(diagnosticVersion(have, latestVersion(false))) {
		return
	}
	if remote == nil {
		for check := range s.collectDiagnostics(ctx) {
			if !progress(check) {
				return
			}
		}
		if r.Context().Err() != nil && len(report.Checks) < len(diagnosticProbeIDs)+2 {
			return
		}
	} else {
		seen := make(map[string]bool)
		for {
			var check diagnosticCheck
			err := remote.Decode(&check)
			if err != nil {
				if r.Context().Err() != nil {
					if len(seen) < len(diagnosticProbeIDs) {
						return // The user stopped an unfinished run.
					}
				} else if !errors.Is(err, io.EOF) && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					fail("节点自检中断，请重试")
					return
				}
				break
			}
			if !slices.Contains(diagnosticProbeIDs, check.ID) || seen[check.ID] {
				continue
			}
			seen[check.ID] = true
			if !progress(check) {
				return
			}
		}
		for _, check := range missingDiagnosticChecks(seen, errors.Is(ctx.Err(), context.DeadlineExceeded)) {
			if !progress(check) {
				return
			}
		}
	}
	report.MS = time.Since(start).Milliseconds()
	// A finished report should survive a browser closing before it reads it.
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer stop()
	if err := s.saveDiagnosticReport(saveCtx, device, report); err != nil {
		log.Printf("diagnostics: save report: %v", err)
		fail("自检结果保存失败")
		return
	}
	if err := send(report); err != nil && r.Context().Err() == nil {
		log.Printf("diagnostics: send report: %v", err)
	}
}

func (s *Server) saveDiagnosticReport(ctx context.Context, device Device, report diagnosticReport) error {
	return s.saveMachineReport(ctx, device, diagnosticReportKey(device), report)
}

func (s *Server) nodeDiagnostics(w http.ResponseWriter, r *http.Request) {
	send, err := machineReportFrames(w)
	if err != nil {
		log.Printf("diagnostics: start node checks: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), nodeDiagnosticLimit)
	defer cancel()
	for check := range s.collectDiagnostics(ctx) {
		if err := send(check); err != nil {
			if ctx.Err() == nil {
				log.Printf("diagnostics: send node check: %v", err)
			}
			return
		}
	}
}
