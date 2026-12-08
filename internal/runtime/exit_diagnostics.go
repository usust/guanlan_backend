package runtime

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type containerExitError struct {
	id, service string
	info        containerInfo
}

func (e *containerExitError) Error() string {
	state := e.info.State
	message := fmt.Sprintf("系统 %s 启动后退出（退出码 %d）", e.service, state.ExitCode)
	if state.OOMKilled {
		message += "，Docker 已确认容器因内存不足被终止"
	}
	if detail := diagnosticText([]byte(state.Error)); detail != "" {
		message += "。Docker 报错：" + detail
	}
	return message
}

// Only administrator verification calls this before cleanup. Service output
// may contain challenge answers and must stay out of participant responses.
func (e *Engine) verificationError(ctx context.Context, err error) error {
	var exit *containerExitError
	if !errors.As(err, &exit) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, readErr := e.recentContainerLogs(ctx, exit.id, exit.info.Config.Tty)
	if readErr != nil {
		return fmt.Errorf("%w。未能读取容器启动日志", err)
	}
	if output == "" {
		return fmt.Errorf("%w。容器未留下可显示的标准输出或标准错误", err)
	}
	return fmt.Errorf("%w。最近的容器启动日志：\n%s", err, output)
}

func (e *Engine) recentContainerLogs(ctx context.Context, id string, tty bool) (string, error) {
	path := "http://docker/containers/" + url.PathEscape(id) + "/logs?stdout=1&stderr=1&tail=32"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Docker logs returned HTTP %d", resp.StatusCode)
	}
	// The configured log file holds 5 MB. Allow room for frame headers and
	// bound the response even when the application prints one very long line.
	const maxResponse = 6 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxResponse {
		return "", errors.New("Docker log response exceeds size limit")
	}
	if tty {
		return diagnosticText(raw), nil
	}
	// For non-TTY containers Docker prefixes each stdout/stderr payload
	// with an 8-byte header. Compact payloads in place, in arrival order.
	output := raw[:0]
	for len(raw) > 0 {
		if len(raw) < 8 || (raw[0] != 1 && raw[0] != 2) {
			return "", errors.New("invalid Docker log frame")
		}
		size := binary.BigEndian.Uint32(raw[4:8])
		raw = raw[8:]
		if uint64(size) > uint64(len(raw)) {
			return "", io.ErrUnexpectedEOF
		}
		output = append(output, raw[:size]...)
		raw = raw[size:]
	}
	return diagnosticText(output), nil
}

var ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func diagnosticText(raw []byte) string {
	const maxDisplay = 4096
	truncated := len(raw) > maxDisplay
	if truncated {
		raw = raw[len(raw)-maxDisplay:]
		for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
			raw = raw[1:]
		}
	}
	text := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansiCSI.ReplaceAllString(string(raw), ""))
	text = strings.TrimSpace(text)
	if truncated && text != "" {
		return "…\n" + text
	}
	return text
}
