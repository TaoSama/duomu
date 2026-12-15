package duomu

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

const (
	diskScanPath       = "/api/disk-scan"
	nodeDiskScanPath   = "/api/node/disk-scan"
	nodeDiskScanHeader = "X-Collie-Disk-Scan"
	diskScanKey        = "disk-scan:"
	diskPreviewQuery   = "preview"
	diskNodeGrace      = 10 * time.Second // tunnel setup and delivery of the final frame
	diskScanSettle     = 100 * time.Millisecond
)

type diskScanResult struct {
	report diskReport
	err    error
}

type diskScanFrame struct {
	Progress *diskReport `json:"progress,omitempty"`
	Error    string      `json:"error,omitempty"`
	Report   *diskReport `json:"report,omitempty"`
}

func (s *Server) getDiskScan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	device, ok := s.machineReportDevice(r)
	if !ok {
		machineReportError(w, 404, "找不到这台电脑", "unknown_machine")
		return
	}
	var report diskReport
	found, err := s.loadMachineReport(r.Context(), machineReportKey(diskScanKey, device), &report)
	if err != nil {
		log.Printf("disk scan: read report: %v", err)
		machineReportError(w, 500, "读不到上次扫描结果", "")
		return
	}
	if !found {
		writeJSON(w, 200, nil)
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("known_at")); err == nil && at.Equal(report.At) {
		writeJSON(w, http.StatusOK, map[string]bool{"unchanged": true})
		return
	}
	writeJSON(w, 200, report)
}

func (s *Server) startDiskScan(w http.ResponseWriter, r *http.Request) {
	device, ok := s.machineReportDevice(r)
	if !ok {
		machineReportError(w, 404, "找不到这台电脑", "unknown_machine")
		return
	}
	if _, running := s.diskScanRuns.LoadOrStore(device.ID, true); running {
		diskScanBusy(w)
		return
	}
	defer s.diskScanRuns.Delete(device.ID)
	persist := func(report diskReport) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		defer cancel()
		return s.saveMachineReport(ctx, device, machineReportKey(diskScanKey, device), report)
	}
	if device.ID == "" {
		s.streamDiskScan(w, r, persist)
		return
	}
	machine, err := s.herdr.machine(device.ID)
	if err != nil {
		machineReportError(w, 409, "电脑离线，现在扫不了", "offline")
		return
	}
	if !machine.diskScan {
		machineReportError(w, 409, "这台电脑的 Collie 还不会扫描目录", "old_node")
		return
	}
	s.relayDiskScan(w, r, machine, persist)
}

func (s *Server) relayDiskScan(w http.ResponseWriter, r *http.Request, machine *Machine, persist func(diskReport) error) {
	ctx, cancel := context.WithTimeout(r.Context(), diskScanLimit+diskNodeGrace)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+nodeDiskScanPath, nil)
	if err != nil {
		log.Printf("disk scan: build node request: %v", err)
		machineReportError(w, 500, "无法发起节点扫描", "")
		return
	}
	preview := r.URL.Query().Get(diskPreviewQuery) == "1"
	if preview {
		query := req.URL.Query()
		query.Set(diskPreviewQuery, "1")
		req.URL.RawQuery = query.Encode()
	}
	resp, err := machine.client.Do(req)
	if err != nil {
		machineReportError(w, 502, "节点没有回应扫描请求", "")
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		machineReportError(w, 409, "这台电脑的 Collie 还不会扫描目录", "old_node")
		return
	case http.StatusConflict:
		diskScanBusy(w)
		return
	case http.StatusOK:
	default:
		machineReportError(w, 502, "节点无法开始扫描", "")
		return
	}
	send, err := machineReportFrames(w)
	if err != nil {
		log.Printf("disk scan: start node report: %v", err)
		return
	}
	decoder := json.NewDecoder(resp.Body)
	for {
		var frame diskScanFrame
		if err := decoder.Decode(&frame); err != nil {
			if r.Context().Err() == nil {
				sendDiskFrame(r, send, diskScanFrame{Error: "节点扫描中断，请重新扫描"})
			}
			return
		}
		if frame.Report != nil {
			sendDiskResult(r, send, *frame.Report, persist)
			return
		}
		if frame.Progress != nil {
			sample := diskProgressPreview(*frame.Progress, preview)
			frame.Progress = &sample
		}
		if !sendDiskFrame(r, send, frame) || frame.Error != "" {
			return
		}
	}
}

func (s *Server) nodeDiskScan(w http.ResponseWriter, r *http.Request) {
	s.streamDiskScan(w, r, nil)
}

func diskScanBusy(w http.ResponseWriter) {
	machineReportError(w, 409, "这台电脑正在扫描，请稍后重试", "running")
}

func (s *Server) streamDiskScan(w http.ResponseWriter, r *http.Request, persist func(diskReport) error) {
	s.streamDiskScanWith(w, r, persist, diskScanLimit, func(ctx context.Context, progress func(diskReport)) (diskReport, error) {
		return scanDisk(ctx, s.home, diskRoots(s.home), progress)
	})
}

func (s *Server) streamDiskScanWith(w http.ResponseWriter, r *http.Request, persist func(diskReport) error, limit time.Duration, run func(context.Context, func(diskReport)) (diskReport, error)) {
	if !s.diskScanRunning.CompareAndSwap(false, true) {
		diskScanBusy(w)
		return
	}
	send, err := machineReportFrames(w)
	if err != nil {
		s.diskScanRunning.Store(false)
		log.Printf("disk scan: start report: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	progress := make(chan diskReport, 1)
	done := make(chan diskScanResult, 1)
	last := diskReport{At: time.Now(), Home: s.home}
	preview := r.URL.Query().Get(diskPreviewQuery) == "1"
	sendProgress := func(sample diskReport) bool {
		sample = diskProgressPreview(sample, preview)
		return sendDiskFrame(r, send, diskScanFrame{Progress: &sample})
	}
	// A syscall stalled on the home filesystem may outlive the HTTP request.
	// Keep one walker per machine until the syscall returns.
	go func() {
		report, err := run(ctx, func(p diskReport) {
			// Replace a queued sample when the network writer falls behind.
			select {
			case <-progress:
			default:
			}
			progress <- p
		})
		s.diskScanRunning.Store(false)
		done <- diskScanResult{report, err}
	}()

	complete := func(result diskScanResult) {
		if result.err != nil {
			log.Printf("disk scan: scan filesystem: %v", result.err)
			sendDiskFrame(r, send, diskScanFrame{Error: "无法读取这台电脑的磁盘容量"})
			return
		}
		sendDiskResult(r, send, result.report, persist)
	}
	for {
		select {
		case last = <-progress:
			if !sendProgress(last) {
				return
			}
		case result := <-done:
			if last.Total == 0 {
				select {
				case last = <-progress:
					if !sendProgress(last) {
						return
					}
				default:
				}
			}
			complete(result)
			return
		case <-ctx.Done():
			result := diskResultAtDeadline(r.Context(), limit, done, progress, last)
			if r.Context().Err() == nil {
				complete(result)
			}
			return
		}
	}
}

func sendDiskResult(r *http.Request, send func(any) error, report diskReport, persist func(diskReport) error) {
	if persist != nil {
		if err := persist(report); err != nil {
			log.Printf("disk scan: save report: %v", err)
			sendDiskFrame(r, send, diskScanFrame{Error: "磁盘扫描结果保存失败"})
			return
		}
	}
	sendDiskFrame(r, send, diskScanFrame{Report: &report})
}

func sendDiskFrame(r *http.Request, send func(any) error, frame diskScanFrame) bool {
	if err := send(frame); err != nil {
		if r.Context().Err() == nil {
			log.Printf("disk scan: send report: %v", err)
		}
		return false
	}
	return true
}

// Workers normally finish as soon as their scan context expires. A blocked
// syscall can outlive the request, so keep the last full sample as a fallback.
func diskResultAtDeadline(ctx context.Context, limit time.Duration, done <-chan diskScanResult, progress <-chan diskReport, last diskReport) diskScanResult {
	timer := time.NewTimer(diskScanSettle)
	defer timer.Stop()
	select {
	case result := <-done:
		return result
	case <-timer.C:
	case <-ctx.Done():
	}
	select {
	case last = <-progress:
	default:
	}
	last.Elapsed = limit.Milliseconds()
	last.TimedOut = true
	return diskScanResult{report: last}
}
