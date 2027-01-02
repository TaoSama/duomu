// Package collie is the hub, node and CLI behind the collie command.
package duomu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TaoSama/duomu/web"
)

// version is what `collie version` prints; the main package passes it in.
var (
	version     = "dev"
	licenseText string
)

// SetLicense stores the embedded LICENSE text printed by `collie license`.
func SetLicense(text string) { licenseText = text }

// Main runs the collie command with os.Args.
func Main(v string) {
	version = v
	reapInherited()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println("duomu", version)
			return
		case "license", "--license":
			fmt.Print(licenseText)
			return
		}
		if os.Args[1] == haDeltaCommand {
			os.Exit(runHADelta())
		}
		if os.Args[1] == "node" {
			runNode(os.Args[2:])
			return
		}
		if os.Args[1] == herdrHostCommand {
			runHerdrHost(os.Args[2:])
			return
		}
		if run := builtinExts[strings.TrimPrefix(os.Args[1], "ext-")]; run != nil && strings.HasPrefix(os.Args[1], "ext-") {
			os.Exit(run(os.Args[2:]))
		}
		if _, ok := cliCommands[os.Args[1]]; ok {
			runCLI(os.Args[1], os.Args[2:])
			return
		}
		if os.Args[1] == "serve" {
			os.Args = append(os.Args[:1], os.Args[2:]...)
		}
	}
	serve()
}

const serveUsageHeader = "usage: duomu [serve] [flags]          run the hub\n" +
	"       duomu node --hub <addr> --code <c>   join this computer to a hub\n" +
	"       duomu herdr-host                     keep herdr running under duomu (macOS background service)\n" +
	"       duomu pair [--computer]              new pairing code\n" +
	"       duomu version|license                print version or MIT license\n" +
	"       duomu search [--scope all|chat|worker|topic|memory|file] [--limit 10] [--thread ID] [--json] <query>  search history & memory\n" +
	"       duomu memory [FILE]                  read the human's standing instructions (instructions.md) and notes, or list the files\n" +
	"       duomu ext list | duomu ext do <extension> <action> [--arg k=v]…  list/run enabled extension actions\n" +
	"       duomu reply|say|spawn|send|report|subscribe|stop|answer|show|context|list|search|memory|task|timer|watch|thread|hook|ext|wb|kb|worktree|command-family|ledger|help …\n" +
	"       duomu topic ls|mv|set …                 list, merge, or reclassify topics (use duomu topic --help)\n" +
	"       duomu command-family ls|rm <lark-cli:<family>>  list/revoke granted lark-cli command families\n" +
	"       duomu outbox-gc --instance ID --legacy-writers-stopped  reclaim an ended worker's empty outbox offline\n" +
	"       duomu uploads-gc [--dry-run | --apply] [--grace 24h] [--max-bytes 2GiB] [--local] [--json]  estimate or reclaim unreferenced/over-cap hub uploads\n\n"

func serve() {
	home, _ := os.UserHomeDir()
	addr := flag.String("addr", duomuEnvOr("ADDR", "0.0.0.0:7788"), "listen address")
	sock := flag.String("socket", envOr("HERDR_SOCKET_PATH", defaultHerdrSocket(home)), "herdr API socket")
	token := flag.String("token", duomuEnv("TOKEN"), "access token (default: generated and stored in ~/.duomu/token)")
	publicURL := flag.String("url", duomuEnv("URL"), "address phones and computers should use, e.g. http://10.0.0.5:7788 (default: detected LAN addresses)")
	wbDomain := flag.String("wb-domain", duomuEnv("WB_DOMAIN"), "workbench modules kept by the hub open at <proxy host>.<this domain>, e.g. wb.example.com (same site as Duomu; default: off)")
	standby := flag.Bool("standby", duomuEnv("STANDBY") == "1", "run this hub in warm standby mode (stays passive until promoted)")
	primaryURL := flag.String("primary", duomuEnv("PRIMARY"), "primary hub URL to replicate from when running with --standby")
	advertiseURL := flag.String("advertise", duomuEnv("ADVERTISE"), "public URL advertised by this standby hub")
	haToken := flag.String("ha-token", duomuEnv("HA_TOKEN"), "dedicated HA peer token (separate from master access token; default: ~/.duomu/ha_token)")
	leaseURL := flag.String("lease-url", duomuEnv("HA_LEASE_URL"), "optional exclusive HA lease arbiter URL for split-brain-safe automatic failover")
	ephemeral := flag.Bool("ephemeral", duomuEnv("EPHEMERAL") == "1" || ephemeralHome(collieDir()),
		"close the Router and workers this hub started when it exits (default: on when DUOMU_HOME is under the temp dir; a production hub keeps them across restarts)")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, serveUsageHeader)
		fmt.Fprintf(os.Stderr, "duomu say <<'EOF'\nYour message\nEOF\n\n%s\n\n", cliTextUsage)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "duomu: unknown command %q\n", flag.Arg(0))
		flag.Usage()
		os.Exit(2)
	}

	runSelfMigration(selfMigrationOptions{Role: "hub"})
	dir, err := resolveDataDir(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "duomu:", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	processLock, err := lockHubProcess(dir, hubProcessLockWait)
	if err != nil {
		log.Fatal(err)
	}
	defer processLock.Close()
	if *token == "" {
		*token = loadOrCreateToken(filepath.Join(dir, "token"), filepath.Join(home, ".config/collie/token"))
	} else {
		os.WriteFile(filepath.Join(dir, "token"), []byte(*token+"\n"), 0o600)
	}

	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	srv := &Server{herdr: newHerdr(*sock, host, home), token: *token, home: home, web: web.FS, bootAt: time.Now()}
	defer srv.previews.close()
	srv.herdr.logged = srv.promptLogged
	if *publicURL != "" {
		srv.publicURLs = strings.Split(*publicURL, ",")
	}
	if *standby {
		removeStandbyLeftovers(dir)
	} else if _, err := os.Lstat(filepath.Join(dir, haStandbySubdir, haLiveDir)); err == nil {
		removeSwitchLeftovers(dir, false)
	} else if !os.IsNotExist(err) {
		log.Printf("ha: look for interrupted switch: %v", err)
	}
	pinnedDBInfo, handoverDBErr := verifyAndPinHandoverInstalledDB(dir)
	var sup *Super
	if handoverDBErr != nil {
		log.Printf("ha: installed database check failed before open (writes disabled): %v", handoverDBErr)
		sup, err = newSuperFencedMemory(srv, dir)
	} else {
		sup, err = newSuper(srv, dir)
		if err == nil && pinnedDBInfo != nil {
			if afterFI, statErr := os.Lstat(filepath.Join(dir, "herd.db")); statErr != nil || !afterFI.Mode().IsRegular() || !os.SameFile(pinnedDBInfo, afterFI) {
				_ = sup.db.Close()
				sup.releaseHubLiveLock()
				handoverDBErr = fmt.Errorf("installed database file changed during open (inode mismatch)")
				log.Printf("ha: %v (writes disabled)", handoverDBErr)
				pinnedDBInfo = nil
				sup, err = newSuperFencedMemory(srv, dir)
			}
		}
	}
	if err != nil {
		log.Fatalf("open %s: %v", dir, err)
	}
	defer func() { srv.currentSuper().releaseHubLiveLock() }()
	srv.setSuper(sup)
	startRouterDeletionWatch(sup.routerDir())
	defer stopRouterDeletionWatch(sup.routerDir())
	var extWarnings []string
	var extLoadErr error
	srv.ext, extWarnings, extLoadErr = newExtHostChecked(srv, sup, dir)
	if extLoadErr != nil {
		log.Printf("ext: init host failed (writes disabled): %v", extLoadErr)
	} else {
		sup.wb.ext = srv.ext
		sup.reconcileStaleConvErrors()
	}
	srv.auths = newAuth(sup.db, *token)
	srv.auths.onRevoke = srv.revokeDevice
	srv.dataDir = dir
	if *haToken == "" {
		*haToken = loadOrCreateToken(filepath.Join(dir, "ha_token"), "")
	} else {
		_ = os.WriteFile(filepath.Join(dir, "ha_token"), []byte(strings.TrimSpace(*haToken)+"\n"), 0o600)
	}
	srv.ha = newHAManager(srv, sup.db, dir, HAOptions{
		Standby:      *standby,
		PrimaryURL:   *primaryURL,
		AdvertiseURL: *advertiseURL,
		PeerToken:    strings.TrimSpace(*haToken),
		LeaseURL:     strings.TrimSpace(*leaseURL),
	})
	srv.haReexec = func(reason string) {
		exe, err := executablePath()
		if err != nil {
			log.Printf("ha: locate executable for restart (%s): %v", reason, err)
			os.Exit(1)
		}
		srv.beginRestart("ha_switch")
		clearServiceReady(dir, "hub")
		log.Printf("ha: restarting in place after database swap (%s)", reason)
		err = syscall.Exec(exe, os.Args, append(os.Environ(), updatedEnv+"=1"))
		log.Printf("ha: exec after database swap (%s) failed: %v", reason, err)
		os.Exit(1)
	}
	if pinnedDBInfo != nil {
		srv.ha.setVerifiedInstalledDBInfo(pinnedDBInfo)
	}
	if handoverDBErr != nil {
		srv.ha.setBootLoadError(handoverDBErr)
	} else if extLoadErr != nil {
		srv.ha.setBootLoadError(extLoadErr)
	} else if len(extWarnings) > 0 {
		srv.ha.setLoadWarnings(extWarnings)
	}
	srv.kbPlacement, err = newKBPlacement(srv, dir)
	if err != nil {
		log.Fatalf("knowledge-base placement: %v", err)
	}
	srv.kbResourceHop = srv.kbPlacement.serveResource
	if err := srv.ha.restoreKBSnapshotOwner(); err != nil {
		log.Printf("ha: read standby knowledge-base placement: %v", err)
	}
	srv.wbDomain, srv.wbGate = strings.ToLower(strings.Trim(*wbDomain, ". ")), newWBGate()
	loadAgentNames(sup.db, srv.herdr)
	loadAgentRuns(sup.db, srv.herdr)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	tcp := ln.Addr().(*net.TCPAddr)
	srv.port = tcp.Port
	// The CLI (used by router and worker sessions) finds the server here.
	os.WriteFile(filepath.Join(dir, "addr"), []byte(fmt.Sprintf("127.0.0.1:%d\n", tcp.Port)), 0o600)
	printBanner(srv, tcp, *token)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go maintainCodexCache(ctx)
	go runReportOutboxWith(ctx, srv.isolatedWorkerLiveness)
	go srv.ha.Run(ctx)
	srv.setHARuntimeFactory(ctx, func(rctx context.Context) {
		var wg sync.WaitGroup
		launch := func(fn func()) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				fn()
			}()
		}
		if sp := srv.currentSuper(); sp != nil {
			if sp.checkRouterWritable() == nil {
				sp.wb.refreshIndex()
			}
			launch(func() { sp.Run(rctx) })
		}
		if srv.kbPlacement != nil {
			launch(func() { srv.kbPlacement.run(rctx) })
		}
		if srv.ext != nil {
			launch(func() { srv.ext.Run(rctx) })
		}
		launch(func() { srv.watchEndings(rctx) })
		launch(func() { srv.watchAutoArchive(rctx) })
		wg.Wait()
	})
	if srv.ha.ShouldRunActiveRuntime() {
		srv.startActiveRuntime()
	}
	srv.sysmon = startSysmon(ctx, home)
	srv.sysmon.enableMemSnapshots(dir, "hub")
	if mh, err := startMetricsHub(ctx, srv, dir); err != nil {
		log.Printf("metrics: open %s: %v", filepath.Join(dir, metricsDBFilename), err)
	} else {
		srv.metrics = mh
		defer mh.Close()
	}
	if uh, err := startUsageHub(ctx, srv, dir); err != nil {
		log.Printf("usage: open %s: %v", filepath.Join(dir, usageDBFilename), err)
	} else {
		srv.usage = uh
		defer uh.Close()
	}

	srv.startXferHousekeep(ctx, dir)
	hs := &http.Server{Handler: srv.Routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.beginRestart("shutdown")
		clearServiceReady(dir, "hub")
		srv.auths.save()
		sc, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		hs.Shutdown(sc)
	}()
	go signalHubReady(ctx, dir, tcp, *token)
	if err := hs.Serve(ln); err != nil && err != http.ErrServerClosed {
		clearServiceReady(dir, "hub")
		srv.previews.close()
		log.Fatal(err)
	}
	clearServiceReady(dir, "hub")
	srv.shutdownSuper(*ephemeral)
	os.Remove(filepath.Join(dir, "addr"))
}

func (srv *Server) shutdownSuper(ephemeral bool) {
	// Keep the database installed until the last write has completed.
	srv.haWriteMu.RLock()
	defer srv.haWriteMu.RUnlock()
	sup := srv.sup
	srv.getSessionIndexer().stop()
	sup.stopSearchBackfill()
	sup.endLifetime()
	if ephemeral {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		log.Printf("ephemeral hub: closed %d workspace(s) it started", sup.closeOwnAgents(cctx))
		cancel()
	}
	recallCtx, cancelRecalls := context.WithTimeout(context.Background(), observedRecallPersistTimeout)
	if err := srv.ext.store.closeRecallWriter(recallCtx); err != nil {
		log.Printf("ext: flush observed recalls on shutdown: %v", err)
	}
	cancelRecalls()
	sup.FlushForShutdown()
}

func (s *Server) isolatedWorkerLiveness(instanceID string) (isolatedWorkerLiveness, time.Time) {
	return s.currentSuper().isolatedWorkerLiveness(instanceID)
}

// Publish the replacement together with its shutdown state. beginRestart may
// also run inside a business request that already holds haWriteMu for reading.
func (s *Server) currentSuper() *Super {
	s.restart.mu.Lock()
	defer s.restart.mu.Unlock()
	return s.sup
}

func (s *Server) setSuper(sup *Super) {
	s.restart.mu.Lock()
	if s.restart.closed {
		sup.beginShutdown()
	}
	s.sup = sup
	s.restart.mu.Unlock()
	if sup != nil {
		s.seen.attachDB(sup.db)
		if sup.apns != nil {
			sup.apns.authCheck = s.deviceActive
		}
	}
	s.herdr.onChange = func() {
		sup.noteRecoveryTopologyChange()
	}
}

func (s *Server) deviceActive(id, hash string) bool {
	if s == nil || s.auths == nil || id == "" {
		return true
	}
	return s.auths.hasDevice(id, hash)
}

func signalHubReady(ctx context.Context, dataDir string, addr *net.TCPAddr, token string) {
	if dataDir == "" || addr == nil || addr.Port <= 0 {
		return
	}
	host := "127.0.0.1"
	if addr.IP != nil {
		if addr.IP.IsUnspecified() {
			if addr.IP.To4() == nil {
				host = "::1"
			}
		} else if !addr.IP.IsLoopback() {
			host = addr.IP.String()
		} else if addr.IP.To4() == nil {
			host = "::1"
		}
	}
	probeURL := "http://" + net.JoinHostPort(host, fmt.Sprintf("%d", addr.Port)) + "/api/session"
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(15 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
		if err != nil {
			return
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				markServiceReady(dataDir, "hub")
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadOrCreateToken(path, legacy string) string {
	for _, p := range []string{path, legacy} {
		if b, err := os.ReadFile(p); err == nil {
			if t := strings.TrimSpace(string(b)); t != "" {
				if p != path {
					os.WriteFile(path, []byte(t+"\n"), 0o600)
				}
				return t
			}
		}
	}
	buf := make([]byte, 16)
	rand.Read(buf)
	t := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(t+"\n"), 0o600); err != nil {
		log.Printf("warning: could not persist token: %v", err)
	}
	return t
}

func printBanner(s *Server, a *net.TCPAddr, token string) {
	fmt.Println()
	fmt.Println("  duomu · control your agents")
	fmt.Println()
	addrs := []string{fmt.Sprintf("http://127.0.0.1:%d", a.Port)}
	if a.IP.IsUnspecified() {
		addrs = s.addresses(nil)
	} else if !a.IP.IsLoopback() {
		addrs = []string{fmt.Sprintf("http://%s:%d", a.IP, a.Port)}
	}
	for _, h := range addrs {
		fmt.Printf("  %s/?t=%s\n", h, token)
	}
	if a.IP.IsLoopback() {
		fmt.Println("\n  只监听本机。要让手机和其他电脑连进来，用 -addr 0.0.0.0:7788")
		fmt.Println()
		return
	}
	code, _ := s.auths.newCode("browser")
	u := pairURL(addrs[0], code)
	fmt.Println("\n  手机扫码连接（10 分钟内有效；之后用 `duomu pair` 再生成）：")
	fmt.Println()
	printQR(os.Stdout, u)
	fmt.Printf("\n  %s\n\n", u)
}
