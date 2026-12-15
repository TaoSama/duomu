package duomu

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const leaderInputLimit = 16 * 1024

func leaderPrimitive(text string) (string, string) {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	command, body := text, ""
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		command, body = text[:i], text[i:]
	}
	switch command {
	case "/goal", "/loop", "/ultracode":
		return command, strings.TrimLeft(body, " \t")
	}
	return "", ""
}

var leaderMachineHint = regexp.MustCompile(`(?:去|到|在|(?:^|\s)(?i:on|at)\s+)\s*([a-zA-Z0-9][a-zA-Z0-9_.-]*)`)

func leaderMachine(text, fallback string, machines []Machine) (string, error) {
	target := ""
	found := false
	for _, match := range leaderMachineHint.FindAllStringSubmatch(text, -1) {
		for _, m := range machines {
			if strings.EqualFold(m.Name, match[1]) || m.ID == match[1] || m.Local && (match[1] == "hub" || match[1] == "local") {
				if found && target != m.ID {
					return "", fmt.Errorf("请指定一台执行电脑")
				}
				target, found = m.ID, true
			}
		}
	}
	if found {
		return target, nil
	}
	return fallback, nil
}

func (s *Server) resolveLeader(ctx context.Context, st Settings, primitive, body, machine, input string) (leaderRun, error) {
	if len(input) > leaderInputLimit || strings.IndexFunc(input, unicode.IsControl) >= 0 {
		return leaderRun{}, fmt.Errorf("请输入一条单行命令")
	}
	if machine == "" {
		machine = st.WorkerMachine
	}
	machine, err := leaderMachine(body, s.machineByName(machine), s.herdr.Machines())
	if err != nil {
		return leaderRun{}, err
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return leaderRun{}, fmt.Errorf("执行电脑离线：%w", err)
	}
	run := leaderRun{Primitive: primitive, Title: body, Kind: kinds[st.WorkerKind], Alias: st.WorkerAlias, Machine: m.ID,
		MachineName: m.Name, Model: st.WorkerModel, Effort: st.WorkerEffort, Ask: st.AskPermissions}
	first := strings.IndexFunc(body, unicode.IsSpace)
	if first < 0 {
		first = len(body)
	}
	if first > 0 && aliasNameRe.MatchString(body[:first]) {
		snap, ok := s.aliases.get(m.ID)
		if !ok || time.Since(snap.tried) >= aliasFresh {
			rep, err := s.readAliases(ctx, m.ID)
			snap.rep, snap.err = rep, ""
			snap.synced = time.Time{}
			if err == nil {
				snap.synced = time.Now()
			}
		}
		for _, a := range snap.rep.Aliases {
			if snap.err != "" || snap.synced.IsZero() || time.Since(snap.synced) >= aliasFresh {
				break
			}
			if a.Name == body[:first] {
				if a.Kind != run.Kind {
					run.Effort = a.Effort
				}
				run.Alias, run.Kind, run.Model = a.Name, a.Kind, ""
				run.Title = strings.TrimLeft(body[first:], " \t")
				break
			}
		}
	}
	run.Native, run.Note, err = leaderNative(primitive, run.Kind, run.Title)
	if err != nil {
		return run, err
	}
	if run.Alias != "" {
		if _, err = s.aliasOn(ctx, m.ID, run.Alias, run.Kind); err != nil {
			return run, err
		}
	}
	if err := s.agentMissing(m.ID, run.Kind); err != nil {
		return run, err
	}
	cwd := ""
	if m.ID == s.machineByName(st.WorkerMachine) {
		cwd = st.WorkerCwd
	}
	run.Cwd, err = s.leaderDir(m, cwd)
	return run, err
}

func (s *Server) leaderDir(m *Machine, cwd string) (string, error) {
	if m.Local {
		return launchDir(m.Home, cwd)
	}
	return s.remoteDir(m, cwd)
}

func leaderNative(primitive, kind, body string) (command, note string, err error) {
	if strings.TrimSpace(body) == "" {
		return "", "", fmt.Errorf("请在 %s 后输入任务", primitive)
	}
	switch primitive {
	case "/goal":
		switch strings.TrimSpace(body) {
		case "clear", "pause", "resume", "edit", "stop", "off", "reset", "none", "cancel", "status":
			return "", "", fmt.Errorf("请在原会话管理已有目标")
		}
	case "/loop":
		switch kind {
		case "codex":
			return "", "", fmt.Errorf("Codex 不支持 /loop")
		case "agy":
			return leaderSchedule(body)
		}
	case "/ultracode":
		if kind != "claude" {
			return "", "", fmt.Errorf("/ultracode 需要支持工作流的 Claude")
		}
		if !strings.HasPrefix(body, "ultracode:") {
			body = "ultracode: " + body
		}
		return body, "等待 Claude 启动原生工作流", nil
	}
	return primitive + " " + body, "", nil
}

var (
	leaderPrefixPeriod = regexp.MustCompile(`^([0-9]+)([smhd])\s+(.+)$`)
	leaderSuffixPeriod = regexp.MustCompile(`(?i)^(.+?)\s+every\s+([0-9]+)\s+(second|minute|hour|day)s?\s*$`)
)

func leaderSchedule(body string) (string, string, error) {
	prefix, suffix := leaderPrefixPeriod.FindStringSubmatch(body), leaderSuffixPeriod.FindStringSubmatch(body)
	var number, unit, task string
	switch {
	case prefix != nil && suffix != nil:
		return "", "", fmt.Errorf("重复指定间隔")
	case prefix != nil:
		number, unit, task = prefix[1], prefix[2], prefix[3]
	case suffix != nil:
		number, unit, task = suffix[2], strings.ToLower(suffix[3][:1]), suffix[1]
	default:
		return "", "", fmt.Errorf("请给出固定周期，例如 /loop 5m 检查构建")
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return "", "", fmt.Errorf("请输入定时执行的任务")
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > 86400 {
		return "", "", fmt.Errorf("周期须在 1 秒到 24 小时之间")
	}
	minutes := n
	switch unit {
	case "s":
		minutes = (n + 59) / 60
	case "h":
		minutes = n * 60
	case "d":
		minutes = n * 1440
	}
	var cron string
	switch {
	case minutes < 60 && 60%minutes == 0:
		cron = fmt.Sprintf("*/%d * * * *", minutes)
	case minutes == 1440:
		cron = "0 0 * * *"
	case minutes < 1440 && minutes%60 == 0 && 24%(minutes/60) == 0:
		cron = fmt.Sprintf("0 */%d * * *", minutes/60)
	default:
		return "", "", fmt.Errorf("该周期无法等价转换为 cron，请用 5m、1h 或选择 Claude")
	}
	note := fmt.Sprintf("每 %d 分钟执行 · cron %s · 按执行电脑时区，在注册后的下一个匹配时刻首次触发", minutes, cron)
	return "/schedule 按五字段 cron「" + cron + "」重复执行以下指令：" + task, note, nil
}
