//go:build darwin

package duomu

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var darwinProxyCache struct {
	mu    sync.Mutex
	at    time.Time
	http  *url.URL
	https *url.URL
}

// subUsageProxyFunc respects environment proxy variables first, then falls back
// to macOS System Proxy (scutil --proxy) so launchd background nodes work
// seamlessly when the user runs a local proxy client.
func subUsageProxyFunc(req *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(req); err != nil || u != nil {
		return u, err
	}
	hp, sp := readDarwinSystemProxy()
	if req.URL != nil && strings.EqualFold(req.URL.Scheme, "https") && sp != nil {
		return sp, nil
	}
	return hp, nil
}

func readDarwinSystemProxy() (httpProxy, httpsProxy *url.URL) {
	darwinProxyCache.mu.Lock()
	defer darwinProxyCache.mu.Unlock()
	if time.Since(darwinProxyCache.at) < time.Minute {
		return darwinProxyCache.http, darwinProxyCache.https
	}
	darwinProxyCache.at = time.Now()
	darwinProxyCache.http = nil
	darwinProxyCache.https = nil

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return nil, nil
	}
	kv := keyValues(string(out), ":")
	if kv["HTTPEnable"] == "1" {
		if u := buildLocalProxyURL(kv["HTTPProxy"], kv["HTTPPort"]); u != nil {
			darwinProxyCache.http = u
		}
	}
	if kv["HTTPSEnable"] == "1" {
		if u := buildLocalProxyURL(kv["HTTPSProxy"], kv["HTTPSPort"]); u != nil {
			darwinProxyCache.https = u
		}
	}
	if darwinProxyCache.https == nil {
		darwinProxyCache.https = darwinProxyCache.http
	}
	return darwinProxyCache.http, darwinProxyCache.https
}

func buildLocalProxyURL(host, port string) *url.URL {
	port = strings.TrimSpace(port)
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return nil
	}
	host = strings.TrimSpace(host)
	if host == "" {
		host = "127.0.0.1"
	}
	u, err := url.Parse("http://" + host + ":" + port)
	if err != nil {
		return nil
	}
	return u
}

// darwinKeychainSearchStatusJXA queries each keychain in the user's search list
// individually via Security.framework's SecKeychainGetStatus and
// SecKeychainFindGenericPassword (with NULL password pointers so no secret data
// or ACL authorization prompt is triggered). Unlike `/usr/bin/security` and
// `SecItemCopyMatching` (which both swallow KCCursor iteration errors and fall
// back to errSecItemNotFound), a single-keychain SecKeychainFindGenericPassword
// call surfaces KCCursorImpl::next() errors verbatim as raw OSStatus, while
// SecKeychainGetStatus catches inaccessible/corrupt keychains before cursor
// activation can skip them.
const darwinKeychainSearchStatusJXA = `ObjC.import("Foundation");
ObjC.import("Security");
ObjC.bindFunction("SecKeychainCopySearchList", ["int", ["void**"]]);
ObjC.bindFunction("SecKeychainGetStatus", ["int", ["void*", "unsigned int*"]]);
ObjC.bindFunction("SecKeychainFindGenericPassword", [
  "int",
  ["void*", "unsigned int", "char*", "unsigned int", "char*", "unsigned int*", "void**", "void**"],
]);
ObjC.bindFunction("CFArrayGetCount", ["long", ["void*"]]);
ObjC.bindFunction("CFArrayGetValueAtIndex", ["void*", ["void*", "long"]]);
ObjC.bindFunction("CFRelease", ["void", ["void*"]]);
function run(argv) {
  var svc = String(argv[0] || "");
  var acct = argv.length > 1 && argv[1] ? String(argv[1]) : "";
  var svcLen = $(svc).dataUsingEncoding($.NSUTF8StringEncoding).length;
  var acctLen = acct ? $(acct).dataUsingEncoding($.NSUTF8StringEncoding).length : 0;
  var listRef = Ref();
  var listSt = $.SecKeychainCopySearchList(listRef);
  if (listSt !== 0) return String(listSt);
  var list = listRef[0];
  if (!list) return "-25294";
  try {
    var n = $.CFArrayGetCount(list);
    if (n <= 0) return "-25294";
    for (var i = 0; i < n; i++) {
      var kc = $.CFArrayGetValueAtIndex(list, i);
      var kcStRef = Ref();
      var stErr = $.SecKeychainGetStatus(kc, kcStRef);
      if (stErr !== 0) return String(stErr);
      if ((kcStRef[0] & 2) === 0) return "-25293";
      var findSt = $.SecKeychainFindGenericPassword(kc, svcLen, svc, acctLen, acct, null, null, null);
      if (findSt !== -25300) return String(findSt);
    }
    return "-25300";
  } finally {
    $.CFRelease(list);
  }
}`

func probeDarwinKeychainOSStatus(ctx context.Context, service, account string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := []string{"-l", "JavaScript", "-e", darwinKeychainSearchStatusJXA, "--", service}
	if account != "" {
		args = append(args, account)
	}
	out, err := exec.CommandContext(cctx, "/usr/bin/osascript", args...).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

func keychainExitState(ctx context.Context, service, account string, err error) subUsageCredState {
	return darwinKeychainExitState(err, func() (int, error) {
		return probeDarwinKeychainOSStatus(ctx, service, account)
	})
}

// readLocalKeychainSecret reads a generic password from macOS Keychain.
// Never prints or logs the returned bytes.
func readLocalKeychainSecret(ctx context.Context, service string) ([]byte, bool) {
	b, st := readLocalKeychainAccountSecretStatus(ctx, service, "")
	return b, st == credOK
}

// readLocalKeychainAccountSecret reads a generic password from macOS Keychain,
// optionally narrowed to a specific account (-a). Never prints or logs the returned bytes.
func readLocalKeychainAccountSecret(ctx context.Context, service, account string) ([]byte, bool) {
	b, st := readLocalKeychainAccountSecretStatus(ctx, service, account)
	return b, st == credOK
}

func readLocalKeychainAccountSecretStatus(ctx context.Context, service, account string) ([]byte, subUsageCredState) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, credFailed
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	args := []string{"find-generic-password", "-s", service}
	if account != "" {
		args = append(args, "-a", account)
	}
	args = append(args, "-w")
	out, err := exec.CommandContext(cctx, "/usr/bin/security", args...).Output()
	if err != nil {
		return nil, keychainExitState(ctx, service, account, err)
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return nil, credFailed
	}
	return []byte(trimmed), credOK
}

// readLocalKeychainMeta reads non-secret metadata (cdat/mdat) for a generic
// password without -w, so macOS does not display an authorization prompt.
func readLocalKeychainMeta(ctx context.Context, service, account string) (keychainMeta, bool) {
	m, st := readLocalKeychainMetaStatus(ctx, service, account)
	return m, st == credOK
}

func readLocalKeychainMetaStatus(ctx context.Context, service, account string) (keychainMeta, subUsageCredState) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return keychainMeta{}, credFailed
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := []string{"find-generic-password", "-s", service}
	if account != "" {
		args = append(args, "-a", account)
	}
	out, err := exec.CommandContext(cctx, "/usr/bin/security", args...).Output()
	if err != nil {
		return keychainMeta{}, keychainExitState(ctx, service, account, err)
	}
	return parseKeychainMetaOutput(string(out)), credOK
}
