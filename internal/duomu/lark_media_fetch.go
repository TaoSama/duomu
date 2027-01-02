package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkMediaFetchParallel  = 3 // Leave connector workers available for messages and receipts.
	larkInboundMediaBudget  = 20 << 20
	larkMediaFetchTimeout   = 90 * time.Second
	larkMediaRetryWindow    = 3 * time.Minute
	larkMediaExpiredFailure = "飞书附件拉取超时或扩展暂不可用，重试窗口已耗尽"
)

var larkMediaRetryBackoffs = [...]time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	15 * time.Second,
	30 * time.Second,
}

type mediaFetchBackoff struct {
	fails  int
	nextAt time.Time
}

type streamErrReader struct {
	r   io.Reader
	err error
}

func (s *streamErrReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && s.err == nil {
		s.err = err
	}
	return n, err
}

func isRetryableMediaCallErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	return extproto.IsCode(err, extproto.ErrTimeout) ||
		extproto.IsCode(err, extproto.ErrNotRunning) ||
		extproto.IsCode(err, extproto.ErrClosed) ||
		extproto.IsCode(err, extproto.ErrHubUnavailable) ||
		extproto.IsCode(err, extproto.ErrNotReady)
}

type larkMediaFailures struct {
	image, file bool
}

type larkMediaRefKey struct {
	chatID, msgID, key string
}

type fetchedLarkMedia struct {
	ref  extproto.MediaRef
	path string
}

// fetchLarkMediaRefs pulls inbound Feishu attachments referenced by channel.receive
// on demand via connector.inbox.media (preferring streamed file paths over an
// independent HTTP/yamux stream rather than inline base64 over the ext stream).
// retryRefs holds only refs that failed due to transient connector unavailability
// or context cancellation so partial progress is never re-downloaded.
func (h *extHost) fetchLarkMediaRefs(ctx context.Context, refs []extproto.MediaRef) (images, files []string, failures larkMediaFailures, retryRefs []extproto.MediaRef) {
	fetched, _, failures, retryRefs := h.fetchLarkMediaRefsWithOrigin(ctx, refs)
	for _, item := range fetched {
		if item.ref.Kind == "image" {
			images = append(images, item.path)
		} else {
			files = append(files, item.path)
		}
	}
	return images, files, failures, retryRefs
}

func (h *extHost) fetchLarkMediaRefsWithOrigin(ctx context.Context, refs []extproto.MediaRef) (fetched []fetchedLarkMedia, permFailed []extproto.MediaRef, failures larkMediaFailures, retryRefs []extproto.MediaRef) {
	if len(refs) == 0 {
		return nil, nil, failures, nil
	}
	markFailure := func(ref extproto.MediaRef, retry bool) {
		failures.image = failures.image || ref.Kind == "image"
		failures.file = failures.file || ref.Kind == "file"
		if retry {
			retryRefs = append(retryRefs, ref)
		} else {
			permFailed = append(permFailed, ref)
		}
	}

	var run *extRun
	if h != nil {
		run = h.run(larkxID)
	}
	if run == nil || !run.man.has(capInboxRecent) || !run.running() {
		for _, ref := range refs {
			markFailure(ref, true)
		}
		return nil, nil, failures, retryRefs
	}

	remaining := larkInboundMediaBudget
	seen := make(map[larkMediaRefKey]struct{}, len(refs))
	preferPath := h.s != nil && h.home != ""

	for i, ref := range refs {
		if ctx.Err() != nil {
			for _, rem := range refs[i:] {
				k := larkMediaRefKey{chatID: rem.ChatID, msgID: rem.MessageID, key: rem.Key}
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					markFailure(rem, true)
				}
			}
			break
		}
		if ref.ChatID == "" || ref.MessageID == "" || ref.Key == "" || (ref.Kind != "image" && ref.Kind != "file") {
			markFailure(ref, false)
			continue
		}
		k := larkMediaRefKey{chatID: ref.ChatID, msgID: ref.MessageID, key: ref.Key}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		if remaining <= 0 {
			markFailure(ref, false)
			continue
		}

		var blob extproto.Blob
		req := extproto.InboxMediaRequest{
			ChatID:     ref.ChatID,
			MessageID:  ref.MessageID,
			Key:        ref.Key,
			PreferPath: preferPath,
			MaxBytes:   remaining,
		}
		if err := run.call(ctx, extproto.MInboxMedia, req, &blob); err != nil {
			log.Printf("larkx: fetch inbound %s %s/%s: %v", ref.Kind, ref.MessageID, ref.Key, err)
			markFailure(ref, isRetryableMediaCallErr(ctx, err))
			continue
		}

		var (
			saved     string
			written   int64
			retryable bool
			err       error
		)
		switch {
		case blob.Path != "":
			if blob.Size > 0 && blob.Size > int64(remaining) {
				log.Printf("larkx: inbound %s %s exceeds remaining budget (%d > %d)", ref.Kind, ref.MessageID, blob.Size, remaining)
				markFailure(ref, false)
				continue
			}
			run.mu.Lock()
			machine := run.set.Machine
			run.mu.Unlock()
			saved, written, retryable, err = h.saveLarkMediaFromPath(ctx, machine, blob.Path, ref, blob.Mime, remaining)
		case blob.Data != "":
			saved, written, err = saveLarkMediaFromBase64(blob.Data, ref, blob.Mime, remaining)
		default:
			err = errors.New("empty media response")
		}
		if err != nil {
			log.Printf("larkx: save fetched %s %s: %v", ref.Kind, ref.MessageID, err)
			markFailure(ref, ctx.Err() != nil || retryable)
			continue
		}
		remaining -= int(written)
		fetched = append(fetched, fetchedLarkMedia{ref: ref, path: saved})
	}
	return fetched, permFailed, failures, retryRefs
}

func (h *extHost) saveLarkMediaFromPath(ctx context.Context, machine, extPath string, ref extproto.MediaRef, hintMIME string, maxBytes int) (string, int64, bool, error) {
	if machine == "" {
		allowedRoot := filepath.Join(extDir(h.home, larkxID), "data", "media-cache")
		realRoot, err := filepath.EvalSymlinks(allowedRoot)
		if err != nil {
			return "", 0, false, fmt.Errorf("media cache dir unavailable: %w", err)
		}
		realSrc, err := filepath.EvalSymlinks(extPath)
		if err != nil {
			return "", 0, false, fmt.Errorf("cached media missing: %w", err)
		}
		rel, err := filepath.Rel(realRoot, realSrc)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", 0, false, errors.New("cached media path escapes cache root")
		}
		fi, err := os.Stat(realSrc)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > int64(maxBytes) {
			return "", 0, false, errors.New("cached media invalid or too large")
		}
		f, err := os.Open(realSrc)
		if err != nil {
			return "", 0, false, err
		}
		defer f.Close()
		saved, written, err := saveUploadStream(f, ref, hintMIME, maxBytes)
		return saved, written, false, err
	}

	if err := validateRemoteExtMediaPath(larkxID, extPath); err != nil {
		return "", 0, false, err
	}
	if h.s == nil || h.s.herdr == nil {
		return "", 0, true, errors.New("node tunnel unavailable")
	}
	client, err := h.s.herdr.Client(machine)
	if err != nil {
		return "", 0, true, err
	}
	u := "http://node/api/file?download=1&path=" + url.QueryEscape(extPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", 0, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode >= http.StatusInternalServerError ||
			resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusRequestTimeout
		return "", 0, retryable, fmt.Errorf("remote media fetch HTTP %d", resp.StatusCode)
	}
	sr := &streamErrReader{r: resp.Body}
	saved, written, err := saveUploadStream(sr, ref, hintMIME, maxBytes)
	if sr.err != nil {
		if saved != "" {
			_ = os.Remove(saved)
		}
		return "", 0, true, sr.err
	}
	return saved, written, false, err
}

func saveLarkMediaFromBase64(encoded string, ref extproto.MediaRef, hintMIME string, maxBytes int) (string, int64, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(maxBytes) {
		return "", 0, errors.New("media exceeds remaining budget")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", 0, err
	}
	if len(data) == 0 || len(data) > maxBytes {
		return "", 0, errors.New("media empty or exceeds budget")
	}
	return saveUploadStream(bytes.NewReader(data), ref, hintMIME, maxBytes)
}

func saveUploadStream(r io.Reader, ref extproto.MediaRef, hintMIME string, maxBytes int) (string, int64, error) {
	if maxBytes <= 0 {
		return "", 0, errors.New("no media budget remaining")
	}
	headBuf := make([]byte, min(512, maxBytes+1))
	nHead, headErr := io.ReadFull(r, headBuf)
	if headErr != nil && !errors.Is(headErr, io.EOF) && !errors.Is(headErr, io.ErrUnexpectedEOF) {
		return "", 0, headErr
	}
	head := headBuf[:nHead]
	if len(head) == 0 {
		return "", 0, errors.New("empty media")
	}
	if len(head) > maxBytes {
		return "", 0, errors.New("media exceeds budget")
	}

	mime := strings.TrimSpace(strings.Split(hintMIME, ";")[0])
	if mime == "" || mime == "application/octet-stream" {
		detected := strings.TrimSpace(strings.Split(http.DetectContentType(head), ";")[0])
		if detected != "" {
			mime = detected
		}
	}
	if ref.Kind == "image" && !strings.HasPrefix(mime, "image/") && mime != "application/octet-stream" {
		return "", 0, fmt.Errorf("unexpected image mime %q", mime)
	}

	name := strings.TrimSpace(ref.Name)
	if name == "" {
		if ext := imageExt[mime]; ext != "" {
			name = "image" + ext
		} else {
			name = "file"
		}
	}
	f, err := newUpload(name)
	if err != nil {
		return "", 0, err
	}
	dst := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(dst)
	}

	if _, err := f.Write(head); err != nil {
		cleanup()
		return "", 0, err
	}
	total := int64(len(head))
	if headErr == nil {
		restLimit := int64(maxBytes) - total
		copied, err := io.Copy(f, io.LimitReader(r, restLimit+1))
		if err != nil {
			cleanup()
			return "", 0, err
		}
		total += copied
		if total > int64(maxBytes) {
			cleanup()
			return "", 0, errors.New("media exceeds budget")
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dst)
		return "", 0, err
	}
	return dst, total, nil
}

// prefetchTriggerMedia pulls a newly queued trigger's lazy Feishu attachments
// in the background so channel.receive returns immediately while attachments
// are already staged by the time delivery runs.
func (sp *Super) prefetchTriggerMedia(trigID string) {
	if sp == nil || trigID == "" {
		return
	}
	sp.mu.Lock()
	t := sp.triggerInMemoryLocked(trigID)
	hasRefs := t != nil && len(t.LarkMediaRefs) > 0
	sp.mu.Unlock()
	if !hasRefs {
		return
	}
	if done := sp.startTriggerMediaFetch(trigID); done != nil {
		<-done
	}
}

func (sp *Super) larkMediaSlots() chan struct{} {
	sp.mediaSlotsOnce.Do(func() {
		sp.mediaSlots = make(chan struct{}, larkMediaFetchParallel)
	})
	return sp.mediaSlots
}

func (t *Trigger) larkMediaRetryExpired(now time.Time) bool {
	return !t.LarkMediaFirstFailureAt.IsZero() && now.Sub(t.LarkMediaFirstFailureAt) >= larkMediaRetryWindow
}

func (sp *Super) clearMediaFetchBackoff(trigID string) {
	if sp == nil || trigID == "" {
		return
	}
	sp.mediaFetchMu.Lock()
	delete(sp.mediaFetchRetry, trigID)
	sp.mediaFetchMu.Unlock()
}

func (sp *Super) triggerHasPendingLarkMedia(trigID string) bool {
	if sp == nil || trigID == "" {
		return false
	}
	sp.mu.Lock()
	t := sp.triggerInMemoryLocked(trigID)
	pending := t != nil && t.Status == "queued" && len(t.LarkMediaRefs) > 0
	sp.mu.Unlock()
	return pending
}

// failPendingLarkMediaLocked settles a queued trigger whose pending Feishu
// attachments exhausted larkMediaRetryWindow before beginDeliveryLocked ran,
// so no delivery attempt was journaled and no worker ConvTrigger was claimed.
// Callers must hold sp.mu.
func (sp *Super) failPendingLarkMediaLocked(target string, t *Trigger) bool {
	if t == nil || t.Status != "queued" || len(t.LarkMediaRefs) == 0 {
		return false
	}
	who := target
	if who == "" {
		if len(t.Targets) > 0 {
			who = t.Targets[0]
		} else {
			who = routerName
		}
	}
	ref := who
	if who == routerName {
		who = "Duomu"
	}
	notice := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "event",
		Thread: t.Thread,
		At:     sp.now(),
		Ref:    ref,
		Tone:   "error",
		Text:   fmt.Sprintf("没能把消息送进 %s 的终端（#%s）：%s", who, t.ID, larkMediaExpiredFailure),
	}
	if !sp.updateDeliveryLocked([]*Trigger{t}, notice, func(cur *Trigger) {
		cur.Status = "failed"
		cur.Targets = nil
		cur.HoldForHuman = false
		cur.RetryAt, cur.RetryHoldUntil = time.Time{}, time.Time{}
		cur.LarkMediaRefs = nil
		cur.LarkMediaUnavailable = true
		if !tracksDelivery(cur, ref) {
			machine := ""
			if ref == routerName {
				machine = sp.routerMachineLocked()
			} else if w := sp.st.Workers[ref]; w != nil {
				machine = w.Machine
			}
			ensureMap(&cur.DeliveryFailures)
			cur.DeliveryFailures[ref] = deliveryFailure{
				Target:    ref,
				TriggerID: cur.ID,
				Machine:   machine,
				Reason:    larkMediaExpiredFailure,
				FailedAt:  notice.At.UTC(),
				EntryID:   notice.ID,
			}
		}
	}) {
		return false
	}
	sp.appendEntrySilentLocked(notice)
	return true
}

// maybeStartTriggerMediaFetch kicks off a non-blocking background attachment
// download for trigID unless one is already running or waiting on retry backoff.
func (sp *Super) maybeStartTriggerMediaFetch(trigID string, now time.Time) bool {
	if sp == nil || trigID == "" {
		return false
	}
	_, started := sp.startTriggerMediaFetchOpts(trigID, true, now)
	return started
}

// startTriggerMediaFetch deduplicates background attachment downloads per
// trigger and decouples their full larkMediaFetchTimeout from shorter caller
// contexts (such as deliverWait = 30s).
func (sp *Super) startTriggerMediaFetch(trigID string) <-chan struct{} {
	ch, _ := sp.startTriggerMediaFetchOpts(trigID, false, time.Time{})
	return ch
}

func (sp *Super) startTriggerMediaFetchOpts(trigID string, checkBackoff bool, now time.Time) (<-chan struct{}, bool) {
	sp.mediaFetchMu.Lock()
	if sp.mediaFetching == nil {
		sp.mediaFetching = map[string]chan struct{}{}
	}
	if waitCh, busy := sp.mediaFetching[trigID]; busy {
		sp.mediaFetchMu.Unlock()
		return waitCh, false
	}
	if checkBackoff {
		if b, ok := sp.mediaFetchRetry[trigID]; ok && now.Before(b.nextAt) {
			sp.mediaFetchMu.Unlock()
			return nil, false
		}
	}
	slots := sp.larkMediaSlots()
	select {
	case slots <- struct{}{}:
	default:
		sp.mediaFetchMu.Unlock()
		return nil, false // A later tick can retry without starting the timeout.
	}
	doneCh := make(chan struct{})
	sp.mediaFetching[trigID] = doneCh
	sp.mediaFetchMu.Unlock()

	go func() {
		var (
			wake          bool
			clearBackoff  bool
			recordBackoff bool
			resetFails    bool
			backoffNow    time.Time
		)
		defer func() {
			sp.mediaFetchMu.Lock()
			delete(sp.mediaFetching, trigID)
			switch {
			case clearBackoff:
				delete(sp.mediaFetchRetry, trigID)
			case recordBackoff:
				ensureMap(&sp.mediaFetchRetry)
				b := sp.mediaFetchRetry[trigID]
				if resetFails {
					b.fails = 0
				}
				delay := larkMediaRetryBackoffs[min(b.fails, len(larkMediaRetryBackoffs)-1)]
				b.fails++
				b.nextAt = backoffNow.Add(delay)
				sp.mediaFetchRetry[trigID] = b
			}
			<-slots
			close(doneCh)
			sp.mediaFetchMu.Unlock()
			if wake {
				sp.wakeRouterLoop()
			}
		}()

		sp.mu.Lock()
		t := sp.triggerInMemoryLocked(trigID)
		if t == nil || t.Status != "queued" || len(t.LarkMediaRefs) == 0 {
			sp.mu.Unlock()
			clearBackoff = true
			return
		}
		refs := slices.Clone(t.LarkMediaRefs)
		sp.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.Background(), larkMediaFetchTimeout)
		var ext *extHost
		if sp.s != nil {
			ext = sp.extHost()
		}
		fetched, permFailed, _, retryRefs := ext.fetchLarkMediaRefsWithOrigin(fetchCtx, refs)
		cancel()

		var orphanFiles []string
		sp.mu.Lock()
		if cur := sp.triggerInMemoryLocked(trigID); cur != nil && cur.Status == "queued" && len(cur.LarkMediaRefs) > 0 {
			prevUnavail := cur.LarkMediaUnavailable
			active := make(map[larkMediaRefKey]bool, len(cur.LarkMediaRefs))
			for _, r := range cur.LarkMediaRefs {
				active[larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}] = true
			}
			attempted := make(map[larkMediaRefKey]bool, len(refs))
			for _, r := range refs {
				attempted[larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}] = true
			}
			var addedImgs, addedFiles int
			for _, item := range fetched {
				k := larkMediaRefKey{chatID: item.ref.ChatID, msgID: item.ref.MessageID, key: item.ref.Key}
				if !active[k] {
					orphanFiles = append(orphanFiles, item.path)
					continue
				}
				if item.ref.Kind == "image" {
					cur.LarkImages = append(cur.LarkImages, item.path)
					addedImgs++
				} else {
					cur.LarkFiles = append(cur.LarkFiles, item.path)
					addedFiles++
				}
				recordBatchItemFetchedMedia(cur, item.ref, item.path)
			}
			for _, r := range permFailed {
				k := larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}
				if !active[k] {
					continue
				}
				cur.LarkMediaUnavailable = true
				recordBatchItemMediaUnavailable(cur, r)
			}
			var nextRefs []extproto.MediaRef
			seenNext := map[larkMediaRefKey]bool{}
			for _, r := range cur.LarkMediaRefs {
				k := larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}
				if !attempted[k] && !seenNext[k] {
					seenNext[k] = true
					nextRefs = append(nextRefs, r)
				}
			}
			for _, r := range retryRefs {
				k := larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key}
				if active[k] && !seenNext[k] {
					seenNext[k] = true
					nextRefs = append(nextRefs, r)
				}
			}
			refsChanged := !slices.Equal(cur.LarkMediaRefs, nextRefs)
			cur.LarkMediaRefs = nextRefs
			stateChanged := addedImgs > 0 || addedFiles > 0 || refsChanged || cur.LarkMediaUnavailable != prevUnavail
			if len(nextRefs) > 0 && cur.LarkMediaFirstFailureAt.IsZero() {
				cur.LarkMediaFirstFailureAt = sp.now()
				stateChanged = true
			}
			if stateChanged {
				if err := sp.persistTriggerOnlyLocked(cur); err != nil {
					log.Printf("larkx: persist fetched trigger media for %s: %v", trigID, err)
				}
			}
			if len(cur.LarkMediaRefs) == 0 {
				clearBackoff = true
				wake = true
			} else {
				recordBackoff = true
				resetFails = addedImgs > 0 || addedFiles > 0
				backoffNow = sp.now()
			}
		} else {
			for _, item := range fetched {
				orphanFiles = append(orphanFiles, item.path)
			}
			clearBackoff = true
		}
		sp.mu.Unlock()

		for _, p := range orphanFiles {
			_ = os.Remove(p)
		}
	}()

	return doneCh, true
}

// ensureTriggerMedia materializes any pending LarkMediaRefs on trigID into
// hub uploads, deduplicating concurrent calls (e.g. background prefetch and
// delivery). It never holds sp.mu or mediaFetchMu across network I/O and
// returns pending=true whenever refs remain unfetched (still downloading or
// awaiting retry after a transient failure).
func (sp *Super) ensureTriggerMedia(ctx context.Context, trigID string) (images, files []string, unavailable, pending, hadRefs bool) {
	if sp == nil || trigID == "" {
		return nil, nil, false, false, false
	}
	sp.mu.Lock()
	t := sp.triggerInMemoryLocked(trigID)
	if t == nil {
		sp.mu.Unlock()
		return nil, nil, false, false, false
	}
	if len(t.LarkMediaRefs) == 0 {
		imgs := slices.Clone(t.LarkImages)
		fls := slices.Clone(t.LarkFiles)
		unavail := t.LarkMediaUnavailable
		sp.mu.Unlock()
		return imgs, fls, unavail, false, false
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		imgs := slices.Clone(t.LarkImages)
		fls := slices.Clone(t.LarkFiles)
		sp.mu.Unlock()
		return imgs, fls, true, true, true
	}
	sp.mu.Unlock()

	waitCh := sp.startTriggerMediaFetch(trigID)
	if waitCh != nil {
		select {
		case <-waitCh:
		case <-ctx.Done():
		}
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	cur := sp.triggerInMemoryLocked(trigID)
	if cur == nil {
		return nil, nil, false, false, true
	}
	imgs := slices.Clone(cur.LarkImages)
	fls := slices.Clone(cur.LarkFiles)
	stillPending := len(cur.LarkMediaRefs) > 0
	unavail := cur.LarkMediaUnavailable || stillPending
	return imgs, fls, unavail, stillPending, true
}

// resolveIngressEventMediaForSemantic resolves Feishu attachments for semantic
// watch rules. When larkx runs on the same remote machine that executes
// small-model calls (and that node advertises local image support), image refs
// are resolved to validated node-local media-cache paths without pulling image
// bytes across the Hub<->Node tunnel. Image MediaRefs stay attached on ev so a
// matched wake trigger can still lazily fetch them onto Hub when needed.
func (sp *Super) resolveIngressEventMediaForSemantic(ctx context.Context, ev *IngressEvent) {
	if sp == nil || ev == nil || ev.Channel != larkxID || len(ev.MediaRefs) == 0 {
		return
	}
	var ext *extHost
	if sp.s != nil {
		ext = sp.extHost()
	}
	if ext == nil || ext.smallModel == nil || sp.s == nil || sp.s.herdr == nil {
		sp.resolveIngressEventMedia(ctx, ev)
		return
	}
	execMachine := ext.smallModel.sourceMachine(larkxID)
	if execMachine == "" || !sp.s.herdr.SupportsSmallModelLocalImages(execMachine) {
		sp.resolveIngressEventMedia(ctx, ev)
		return
	}
	run := ext.run(larkxID)
	if run == nil || !run.man.has(capInboxRecent) || !run.running() {
		sp.resolveIngressEventMedia(ctx, ev)
		return
	}
	run.mu.Lock()
	larkMachine := run.set.Machine
	run.mu.Unlock()
	if larkMachine != execMachine {
		sp.resolveIngressEventMedia(ctx, ev)
		return
	}

	hasImageRef := false
	for _, ref := range ev.MediaRefs {
		if ref.Kind == "image" {
			hasImageRef = true
			break
		}
	}
	if !hasImageRef {
		sp.resolveIngressEventMedia(ctx, ev)
		return
	}

	var failed larkMediaFailures
	var deferredRefs []extproto.MediaRef
	slots := sp.larkMediaSlots()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		for _, ref := range ev.MediaRefs {
			failed.image = failed.image || ref.Kind == "image"
			failed.file = failed.file || ref.Kind == "file"
		}
		if failed.image && !slices.Contains(ev.Unsupported, "部分飞书图片未能读取") {
			ev.Unsupported = append(ev.Unsupported, "部分飞书图片未能读取")
		}
		if failed.file && !slices.Contains(ev.Unsupported, "部分飞书文件未能读取") {
			ev.Unsupported = append(ev.Unsupported, "部分飞书文件未能读取")
		}
		ev.MediaRefs = nil
		return
	}

	// Process all images and regular files in original order under one shared
	// 20 MiB budget and deduplication set (matching fetchLarkMediaRefsWithOrigin).
	markFailed := func(ref extproto.MediaRef) {
		failed.image = failed.image || ref.Kind == "image"
		failed.file = failed.file || ref.Kind == "file"
	}
	remaining := larkInboundMediaBudget
	seen := make(map[larkMediaRefKey]struct{}, len(ev.MediaRefs))
	preferPath := ext.s != nil && ext.home != ""
	for i, ref := range ev.MediaRefs {
		if ctx.Err() != nil {
			for _, rem := range ev.MediaRefs[i:] {
				k := larkMediaRefKey{chatID: rem.ChatID, msgID: rem.MessageID, key: rem.Key}
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					markFailed(rem)
				}
			}
			break
		}
		if ref.ChatID == "" || ref.MessageID == "" || ref.Key == "" || (ref.Kind != "image" && ref.Kind != "file") {
			markFailed(ref)
			continue
		}
		k := larkMediaRefKey{chatID: ref.ChatID, msgID: ref.MessageID, key: ref.Key}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		if remaining <= 0 {
			markFailed(ref)
			continue
		}
		var blob extproto.Blob
		req := extproto.InboxMediaRequest{
			ChatID:     ref.ChatID,
			MessageID:  ref.MessageID,
			Key:        ref.Key,
			PreferPath: ref.Kind == "image" || preferPath,
			MaxBytes:   remaining,
		}
		if err := run.call(ctx, extproto.MInboxMedia, req, &blob); err != nil {
			log.Printf("larkx: resolve semantic %s %s/%s: %v", ref.Kind, ref.MessageID, ref.Key, err)
			markFailed(ref)
			continue
		}
		if ref.Kind == "image" && blob.Path != "" && validateRemoteExtMediaPath(larkxID, blob.Path) == nil {
			if blob.Size > 0 && blob.Size > int64(remaining) {
				log.Printf("larkx: semantic image %s exceeds remaining budget (%d > %d)", ref.MessageID, blob.Size, remaining)
				markFailed(ref)
				continue
			}
			ev.nodeImageMachine = execMachine
			ev.nodeImages = append(ev.nodeImages, blob.Path)
			ev.nodeImageRefs = append(ev.nodeImageRefs, ref)
			deferredRefs = append(deferredRefs, ref)
			if blob.Size > 0 {
				remaining -= int(blob.Size)
			}
			continue
		}

		var (
			saved   string
			written int64
			err     error
		)
		switch {
		case blob.Path != "":
			if blob.Size > 0 && blob.Size > int64(remaining) {
				log.Printf("larkx: inbound %s %s exceeds remaining budget (%d > %d)", ref.Kind, ref.MessageID, blob.Size, remaining)
				markFailed(ref)
				continue
			}
			saved, written, _, err = ext.saveLarkMediaFromPath(ctx, execMachine, blob.Path, ref, blob.Mime, remaining)
		case blob.Data != "":
			saved, written, err = saveLarkMediaFromBase64(blob.Data, ref, blob.Mime, remaining)
		default:
			err = errors.New("empty media response")
		}
		if err != nil {
			log.Printf("larkx: save semantic %s %s: %v", ref.Kind, ref.MessageID, err)
			markFailed(ref)
			continue
		}
		remaining -= int(written)
		if ref.Kind == "image" {
			ev.Images = append(ev.Images, saved)
		} else {
			ev.Files = append(ev.Files, saved)
		}
	}

	if failed.image && !slices.Contains(ev.Unsupported, "部分飞书图片未能读取") {
		ev.Unsupported = append(ev.Unsupported, "部分飞书图片未能读取")
	}
	if failed.file && !slices.Contains(ev.Unsupported, "部分飞书文件未能读取") {
		ev.Unsupported = append(ev.Unsupported, "部分飞书文件未能读取")
	}
	ev.MediaRefs = deferredRefs
}

// resolveIngressEventMedia fetches lazy Feishu attachments for an asynchronous
// semantic watch event before the small-model classifier or downstream wake
// inspects ev.Images / ev.Files.
func (sp *Super) resolveIngressEventMedia(ctx context.Context, ev *IngressEvent) {
	if sp == nil || ev == nil || ev.Channel != larkxID || len(ev.MediaRefs) == 0 {
		return
	}
	var ext *extHost
	if sp.s != nil {
		ext = sp.extHost()
	}
	var imgs, fls []string
	var failed larkMediaFailures
	slots := sp.larkMediaSlots()
	select {
	case slots <- struct{}{}:
		imgs, fls, failed, _ = ext.fetchLarkMediaRefs(ctx, ev.MediaRefs)
		<-slots
	case <-ctx.Done():
		for _, ref := range ev.MediaRefs {
			failed.image = failed.image || ref.Kind == "image"
			failed.file = failed.file || ref.Kind == "file"
		}
	}
	ev.Images = append(ev.Images, imgs...)
	ev.Files = append(ev.Files, fls...)
	if failed.image && !slices.Contains(ev.Unsupported, "部分飞书图片未能读取") {
		ev.Unsupported = append(ev.Unsupported, "部分飞书图片未能读取")
	}
	if failed.file && !slices.Contains(ev.Unsupported, "部分飞书文件未能读取") {
		ev.Unsupported = append(ev.Unsupported, "部分飞书文件未能读取")
	}
	ev.MediaRefs = nil
}
