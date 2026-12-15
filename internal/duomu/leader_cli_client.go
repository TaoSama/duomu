package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func leaderCLIAddress(path, token string) (base, endpoint string, err error) {
	action, ok := strings.CutPrefix(path, "/api/super/")
	if !ok {
		return "", "", fmt.Errorf("此命令超出当前任务的范围")
	}
	switch action {
	case "spawn", "send", "stop", "list", "report":
	default:
		return "", "", fmt.Errorf("此命令超出当前任务的范围")
	}
	if token == "" || os.Getenv("HERDR_PANE_ID") == "" {
		return "", "", fmt.Errorf("需要在托管会话中运行此命令")
	}
	if c, ok := loadNodeConfig(); ok {
		base = strings.TrimRight(c.Hub, "/")
	} else {
		addr, err := os.ReadFile(filepath.Join(collieDir(), "addr"))
		if err != nil {
			return "", "", fmt.Errorf("无法读取 Hub 地址：%w", err)
		}
		base = strings.TrimSpace(string(addr))
		if !strings.Contains(base, "://") {
			base = "http://" + base
		}
	}
	return base, "/api/leader/" + action, nil
}
