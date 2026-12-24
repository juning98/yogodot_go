package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var claudeUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Claude Code 上报 cliSessionId，桌面版通过另一个 UUID 标识同一会话。
// 只在按下旋钮时查找，不改变会话键，也不读取 CLI 对话记录。
func claudeDesktopID(raw string) string {
	if !claudeUUID.MatchString(raw) {
		return raw // 已是 local_… 或其他类型的标识。
	}
	config, _ := os.UserConfigDir()
	bases := []string{config}
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); !strings.EqualFold(local, config) {
			bases = append(bases, local)
		}
	}
	// 跳转总超时 1.5 秒，为桌面打开链接、激活窗口留出时间。
	deadline := time.Now().Add(500 * time.Millisecond)
	var match string
	var buf bytes.Buffer // 仅一次跳转内复用。查找结束后不保留桌面元数据。
	for _, base := range bases {
		if !filepath.IsAbs(base) {
			continue
		}
		for _, app := range []string{"Claude", "Claude-3p"} {
			root := filepath.Join(base, app, "claude-code-sessions")
			err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if time.Now().After(deadline) {
					return errors.New("Claude 会话查找超时")
				}
				if err != nil {
					return nil
				}
				if d.IsDir() {
					// 桌面版把元数据放在账户、组织两级目录下，跳过更深的内容。
					if strings.Count(path[len(root):], string(filepath.Separator)) > 2 {
						return fs.SkipDir
					}
					return nil
				}
				if !d.Type().IsRegular() {
					return nil
				}
				id, ok := strings.CutSuffix(d.Name(), ".json")
				if !ok || !strings.HasPrefix(id, "local_") || !claudeUUID.MatchString(id[len("local_"):]) {
					return nil
				}
				if !matchesClaudeSession(path, id, raw, &buf) {
					return nil
				}
				if match != "" && match != id {
					return errors.New("Claude 会话对应多个桌面编号")
				}
				match = id
				return nil
			})
			if err != nil || time.Now().After(deadline) {
				return raw
			}
		}
	}
	if match == "" {
		return raw
	}
	return match
}

func matchesClaudeSession(path, localID, cliID string, buf *bytes.Buffer) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	const maxMetadata = 1 << 20
	buf.Reset()
	n, err := buf.ReadFrom(io.LimitReader(f, maxMetadata+1))
	if err != nil || n > maxMetadata {
		return false
	}
	var meta struct {
		SessionID    string `json:"sessionId"`
		CLISessionID string `json:"cliSessionId"`
	}
	return json.Unmarshal(buf.Bytes(), &meta) == nil && meta.SessionID == localID && strings.EqualFold(meta.CLISessionID, cliID)
}
