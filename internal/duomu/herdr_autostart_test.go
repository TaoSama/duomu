package duomu

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func newShortHerdrHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "collie-herdr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func listenFakeHerdrSocket(t *testing.T, sock string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
}

func withMockHerdrStart(t *testing.T, fn func() bool) *atomic.Int32 {
	t.Helper()
	orig := startHerdrServerFn
	t.Cleanup(func() { startHerdrServerFn = orig })
	var starts atomic.Int32
	startHerdrServerFn = func() bool {
		starts.Add(1)
		if fn != nil {
			return fn()
		}
		return true
	}
	return &starts
}

func assertDialAutoStarts(t *testing.T, sock string, starts *atomic.Int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := dialHerdr(ctx, sock)
	if err != nil {
		t.Fatalf("dialHerdr(%q): %v", sock, err)
	}
	conn.Close()
	if got := starts.Load(); got != 1 {
		t.Fatalf("dialHerdr(%q) auto-start calls = %d; want 1", sock, got)
	}
}

func assertDialNoAutoStart(t *testing.T, sock string, wantErr error, starts *atomic.Int32) {
	t.Helper()
	conn, err := dialHerdr(context.Background(), sock)
	if conn != nil {
		conn.Close()
		t.Fatalf("dialHerdr(%q): expected nil conn", sock)
	}
	if wantErr != nil {
		if !errors.Is(err, wantErr) {
			t.Fatalf("dialHerdr(%q) err = %v; want %v", sock, err, wantErr)
		}
	} else if err == nil {
		t.Fatalf("dialHerdr(%q): expected error", sock)
	}
	if got := starts.Load(); got != 0 {
		t.Fatalf("dialHerdr(%q) auto-start calls = %d; want 0", sock, got)
	}
}

func TestDialHerdrAutoStartPolicy(t *testing.T) {
	t.Run("non-default missing socket does not auto-start", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		starts := withMockHerdrStart(t, nil)
		assertDialNoAutoStart(t, filepath.Join(home, "missing.sock"), syscall.ENOENT, starts)
	})

	t.Run("non-default refused socket does not auto-start", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		stale := filepath.Join(home, "stale.sock")
		ln, err := net.Listen("unix", stale)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		starts := withMockHerdrStart(t, nil)
		assertDialNoAutoStart(t, stale, syscall.ECONNREFUSED, starts)
	})

	t.Run("default socket disabled by COLLIE_NO_AUTO_HERDR=1", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
		starts := withMockHerdrStart(t, nil)
		assertDialNoAutoStart(t, defaultHerdrSocket(home), syscall.ENOENT, starts)
	})

	t.Run("default socket auto-starts and connects", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		sock := defaultHerdrSocket(home)
		starts := withMockHerdrStart(t, func() bool {
			listenFakeHerdrSocket(t, sock)
			return true
		})
		assertDialAutoStarts(t, sock, starts)
	})

	t.Run("default socket uncleaned path auto-starts", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		sock := defaultHerdrSocket(home)
		starts := withMockHerdrStart(t, func() bool {
			listenFakeHerdrSocket(t, sock)
			return true
		})
		assertDialAutoStarts(t, filepath.Join(home, ".config/herdr")+"//herdr.sock", starts)
	})

	t.Run("running non-default socket dials when auto-start disabled", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
		custom := filepath.Join(home, "custom.sock")
		listenFakeHerdrSocket(t, custom)
		starts := withMockHerdrStart(t, nil)

		conn, err := dialHerdr(context.Background(), custom)
		if err != nil {
			t.Fatalf("dialHerdr running custom socket: %v", err)
		}
		conn.Close()
		if starts.Load() != 0 {
			t.Fatalf("auto-start calls = %d; want 0", starts.Load())
		}
	})

	t.Run("default socket via symlinked HOME alias auto-starts", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			homeIsLink  bool
			premakeConf bool
		}{
			{name: "HOME is symlink, dial real path", homeIsLink: true, premakeConf: true},
			{name: "HOME is real, dial symlink path", homeIsLink: false, premakeConf: true},
			{name: "HOME is symlink, config dir not created yet", homeIsLink: true, premakeConf: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := newShortHerdrHome(t)
				realHome, linkHome := filepath.Join(root, "real"), filepath.Join(root, "link")
				if err := os.Mkdir(realHome, 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.premakeConf {
					if err := os.MkdirAll(filepath.Join(realHome, ".config/herdr"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(realHome, linkHome); err != nil {
					t.Fatal(err)
				}

				homeEnv, dialSock := realHome, defaultHerdrSocket(linkHome)
				if tc.homeIsLink {
					homeEnv, dialSock = linkHome, defaultHerdrSocket(realHome)
				}
				t.Setenv("HOME", homeEnv)
				t.Setenv("COLLIE_NO_AUTO_HERDR", "")
				starts := withMockHerdrStart(t, func() bool {
					listenFakeHerdrSocket(t, defaultHerdrSocket(realHome))
					return true
				})
				assertDialAutoStarts(t, dialSock, starts)
			})
		}
	})

	t.Run("default socket via parent dir symlink alias auto-starts", func(t *testing.T) {
		root := newShortHerdrHome(t)
		home := filepath.Join(root, "home")
		confDir := filepath.Join(home, ".config/herdr")
		if err := os.MkdirAll(confDir, 0o700); err != nil {
			t.Fatal(err)
		}
		aliasDir := filepath.Join(root, "herdr-alias")
		if err := os.Symlink(confDir, aliasDir); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		starts := withMockHerdrStart(t, func() bool {
			listenFakeHerdrSocket(t, defaultHerdrSocket(home))
			return true
		})
		assertDialAutoStarts(t, filepath.Join(aliasDir, "herdr.sock"), starts)
	})

	t.Run("final symlink to pending default socket auto-starts", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			setup    func(t *testing.T, root, home string) string
			wantAuto bool
		}{
			{
				name: "absolute symlink to pending default socket",
				setup: func(t *testing.T, root, home string) string {
					alias := filepath.Join(root, "my-herdr.sock")
					if err := os.Symlink(defaultHerdrSocket(home), alias); err != nil {
						t.Fatal(err)
					}
					return alias
				},
				wantAuto: true,
			},
			{
				name: "relative chained symlink to pending default socket",
				setup: func(t *testing.T, root, home string) string {
					hop, alias := filepath.Join(root, "hop.sock"), filepath.Join(root, "chain.sock")
					if err := os.Symlink("home/.config/herdr/herdr.sock", hop); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink("hop.sock", alias); err != nil {
						t.Fatal(err)
					}
					return alias
				},
				wantAuto: true,
			},
			{
				name: "symlink to non-default missing socket",
				setup: func(t *testing.T, root, home string) string {
					alias := filepath.Join(root, "other.sock")
					if err := os.Symlink(filepath.Join(root, "missing.sock"), alias); err != nil {
						t.Fatal(err)
					}
					return alias
				},
			},
			{
				name: "symlink loop does not auto-start",
				setup: func(t *testing.T, root, home string) string {
					a, b := filepath.Join(root, "a.sock"), filepath.Join(root, "b.sock")
					if err := os.Symlink(b, a); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(a, b); err != nil {
						t.Fatal(err)
					}
					return a
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := newShortHerdrHome(t)
				home := filepath.Join(root, "home")
				if err := os.MkdirAll(filepath.Join(home, ".config/herdr"), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				t.Setenv("COLLIE_NO_AUTO_HERDR", "")
				alias := tc.setup(t, root, home)
				starts := withMockHerdrStart(t, func() bool {
					listenFakeHerdrSocket(t, defaultHerdrSocket(home))
					return true
				})
				if tc.wantAuto {
					assertDialAutoStarts(t, alias, starts)
				} else {
					assertDialNoAutoStart(t, alias, nil, starts)
				}
			})
		}
	})

	t.Run("non-default symlink or missing dir plus dotdot does not auto-start", func(t *testing.T) {
		root := newShortHerdrHome(t)
		home, otherSub := filepath.Join(root, "home"), filepath.Join(root, "other", "sub")
		for _, dir := range []string{filepath.Join(home, ".config/herdr"), otherSub} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for _, link := range []string{filepath.Join(home, "link"), filepath.Join(home, ".config/herdr/link")} {
			if err := os.Symlink(otherSub, link); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		starts := withMockHerdrStart(t, nil)

		for _, tricky := range []string{
			filepath.Join(home, "link") + "/../.config/herdr/herdr.sock",
			filepath.Join(home, ".config/herdr/link") + "/../herdr.sock",
			filepath.Join(home, "nope") + "/../.config/herdr/herdr.sock",
		} {
			assertDialNoAutoStart(t, tricky, syscall.ENOENT, starts)
		}
	})

	t.Run("directory-requiring default socket path does not auto-start", func(t *testing.T) {
		root := newShortHerdrHome(t)
		home := filepath.Join(root, "home")
		if err := os.MkdirAll(filepath.Join(home, ".config/herdr"), 0o700); err != nil {
			t.Fatal(err)
		}
		sock := defaultHerdrSocket(home)
		dotLink, slashLink := filepath.Join(root, "dot-link.sock"), filepath.Join(root, "slash-link.sock")
		if err := os.Symlink(sock+"/.", dotLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sock+"/", slashLink); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		starts := withMockHerdrStart(t, nil)

		for _, dirReq := range []string{sock + "/.", sock + "/", sock + "/./.", dotLink, slashLink} {
			assertDialNoAutoStart(t, dirReq, syscall.ENOENT, starts)
		}
	})

	t.Run("Linux abstract address does not auto-start", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("Linux abstract Unix sockets only")
		}
		root := newShortHerdrHome(t)
		home := filepath.Join(root, "home")
		if err := os.MkdirAll(filepath.Join(home, ".config/herdr"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(home, filepath.Join(root, "@fs")); err != nil {
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(root); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chdir(origWD) })

		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		starts := withMockHerdrStart(t, nil)

		for _, addr := range []string{"@fs/.config/herdr/herdr.sock", "\x00" + defaultHerdrSocket(home)} {
			assertDialNoAutoStart(t, addr, syscall.ECONNREFUSED, starts)
		}
	})

	t.Run("default socket stale refused socket auto-starts", func(t *testing.T) {
		home := newShortHerdrHome(t)
		t.Setenv("HOME", home)
		t.Setenv("COLLIE_NO_AUTO_HERDR", "")
		sock := defaultHerdrSocket(home)
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		starts := withMockHerdrStart(t, func() bool {
			os.Remove(sock)
			listenFakeHerdrSocket(t, sock)
			return true
		})
		assertDialAutoStarts(t, sock, starts)
	})
}
