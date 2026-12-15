package duomu

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
)

func cliWatch(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: collie watch add|ls|rm …")
	}
	switch args[0] {
	case "ls", "list":
		fs := flag.NewFlagSet("watch ls", flag.ContinueOnError)
		all := fs.Bool("all", false, "include disabled or expired watches")
		channel := fs.String("channel", "", "filter by extension channel (e.g. larkx)")
		kind := fs.String("kind", "", "filter by kind (watch | rule)")
		if err := parseArgs(fs, args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return err
		}
		q := url.Values{}
		if *all {
			q.Set("all", "1")
		}
		if strings.TrimSpace(*channel) != "" {
			q.Set("channel", strings.TrimSpace(*channel))
		}
		if strings.TrimSpace(*kind) != "" {
			q.Set("kind", strings.TrimSpace(*kind))
		}
		path := "/api/super/watches"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		b, err := cliCall("GET", path, nil)
		if err != nil {
			return err
		}
		var r struct {
			Watches    []*ExtWatchRule `json:"watches"`
			WakeTimers []*Timer        `json:"wake_timers"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		for _, w := range r.Watches {
			state := "off"
			if w.Enabled {
				state = "on"
				if w.Once {
					state = "once"
				}
				if !w.ExpiresAt.IsZero() {
					state += " exp:" + w.ExpiresAt.Local().Format("01-02 15:04")
				}
			}
			dest := w.Action
			if w.Action == watchActionWake {
				dest = "wake->" + orStr(w.Target, "router")
			}
			extra := ""
			if w.LinkedTimerID != "" {
				extra = " [timer:" + w.LinkedTimerID + "]"
			}
			note := w.Note
			if note == "" {
				note = w.Name
			}
			fmt.Printf("%-5s %-18s %-14s %-28s%s  %s\n", w.ID, state, dest, clip(w.Filter.summary(), 28), extra, clip(note, 60))
		}
		for _, t := range r.WakeTimers {
			state := "off"
			if t.Enabled {
				state = "due:" + t.NextRun.Local().Format("01-02 15:04")
			}
			summary := ""
			if t.WakeOn != nil {
				summary = t.WakeOn.summary()
			}
			fmt.Printf("%-5s %-18s %-14s %-28s  %s\n", t.ID, state, "timer->"+orStr(t.Target, "router"), clip(summary, 28), clip(t.Text, 60))
		}
		return nil

	case "rm", "delete", "cancel":
		if len(args) != 2 {
			return fmt.Errorf("usage: collie watch rm <id>")
		}
		return cliPostResult("/api/super/watches/"+url.PathEscape(args[1])+"/delete", nil)

	case "add":
		fs := flag.NewFlagSet("watch add", flag.ContinueOnError)
		channel := fs.String("channel", "", "extension channel id (e.g. larkx, lark-bot, wechat)")
		thread := fs.String("thread", "", "extension thread (ext:<ext>:<chat>[#<topic>])")
		var chats flagList
		fs.Var(&chats, "chat", "chat id, conv id (<ext>:<chat>), or exact chat name (repeatable)")
		topic := fs.String("topic", "", "group topic / root message id")
		scope := fs.String("scope", "", "scope: all | dm | group | doc")
		var senders flagList
		fs.Var(&senders, "from", "sender id or display name (repeatable)")
		var keywords flagList
		fs.Var(&keywords, "keyword", "case-insensitive keyword to match (repeatable)")
		regex := fs.String("regex", "", "RE2 regular expression to match on message text")
		atMe := fs.Bool("at-me", false, "require @-mention")
		action := fs.String("action", watchActionWake, "action on hit: wake | notify | ignore | semantic")
		notify := fs.Bool("notify", false, "shorthand for --action notify (zero-token alert)")
		to := fs.String("to", "", "worker to wake when action=wake (default: router)")
		targetThread := fs.String("target-thread", mainThread, "thread to wake into (default: chat:main)")
		name := fs.String("name", "", "short label for this watch")
		once := fs.Bool("once", false, "disable automatically after the first match")
		includeSelf := fs.Bool("include-self", false, "also match messages sent by your own account")
		expires := fs.String("expires", "", "auto-expire after duration or time (e.g. 24h, at 2026-12-09 12:00)")
		timeout := fs.String("timeout", "", "fallback wake deadline (e.g. 2h, in 2h, at 2026-12-09 12:00); implies --once")
		force := cliTextFlags(fs, "watch add")
		if err := parseArgs(fs, args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return err
		}
		act := strings.TrimSpace(*action)
		if *notify {
			act = watchActionNotify
		}
		note := ""
		if fs.NArg() > 0 || !isTerminal(os.Stdin) {
			t, err := textArg(fs.Args(), os.Stdin, isTerminal(os.Stdin), !*force)
			if err != nil && err != errTextRequired {
				return err
			}
			note = t
		}
		filter := WatchFilter{
			Channel:  strings.TrimSpace(*channel),
			Scope:    strings.TrimSpace(*scope),
			Thread:   strings.TrimSpace(*thread),
			Chats:    []string(chats),
			Topic:    strings.TrimSpace(*topic),
			Senders:  []string(senders),
			AtMe:     *atMe,
			Keywords: []string(keywords),
			Regex:    strings.TrimSpace(*regex),
		}
		if _, _, err := normalizeWatchFilter(filter); err != nil {
			return fmt.Errorf("usage: collie watch add --thread EXT_THREAD | --channel EXT [--chat ID] [--from SENDER] [--keyword KW] [--regex RE] [--action wake|notify|ignore] [--once] [--expires DUR] [--timeout SPEC] [<note>]: %w", err)
		}
		body := map[string]any{
			"name":          strings.TrimSpace(*name),
			"filter":        filter,
			"action":        act,
			"target":        strings.TrimSpace(*to),
			"target_thread": strings.TrimSpace(*targetThread),
			"note":          note,
			"once":          *once,
			"include_self":  *includeSelf,
			"expires":       strings.TrimSpace(*expires),
			"timeout":       strings.TrimSpace(*timeout),
			"owner":         by(),
		}
		return cliPostResult("/api/super/watches", body)
	}
	return fmt.Errorf("unknown watch command %q", args[0])
}
