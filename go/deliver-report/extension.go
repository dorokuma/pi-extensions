package deliverreport

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	maxReportBytes  = 1 << 20
	deliveryTimeout = 35 * time.Second
	waitDelay       = 3 * time.Second
)

var (
	reportAddrRe = regexp.MustCompile(`^t[0-9a-z]+$`)

	dispatchReportBins = func() []string {
		return buildDispatchReportBins(os.UserHomeDir, exec.LookPath)
	}
)

func buildDispatchReportBins(userHome func() (string, error), lookPath func(string) (string, error)) []string {
	seen := make(map[string]bool, 4)
	bins := make([]string, 0, 4)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		cleaned := filepath.Clean(p)
		if !seen[cleaned] {
			seen[cleaned] = true
			bins = append(bins, cleaned)
		}
	}

	add("/usr/local/bin/dispatch-report")
	if userHome != nil {
		if home, err := userHome(); err == nil && strings.TrimSpace(home) != "" && filepath.IsAbs(home) {
			add(filepath.Join(home, ".local", "bin", "dispatch-report"))
		}
	}
	if lookPath != nil {
		if lp, err := lookPath("dispatch-report"); err == nil && strings.TrimSpace(lp) != "" {
			if abs, err := filepath.Abs(lp); err == nil {
				add(abs)
			}
		}
	}
	add("/root/.local/bin/dispatch-report")
	return bins
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []contentBlock `json:"content"`
	Details map[string]any `json:"details"`
	IsError bool           `json:"is_error,omitempty"`
}

func textResult(text string) toolResult {
	return toolResult{
		Content: []contentBlock{{Type: "text", Text: text}},
		Details: map[string]any{},
	}
}

func errorResult(text string) toolResult {
	r := textResult(text)
	r.IsError = true
	return r
}

func boolPtr(v bool) *bool { return &v }

func findDispatchReportBin() string {
	for _, p := range dispatchReportBins() {
		st, err := os.Stat(p)
		if err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func deliverReportToolDef() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:          "deliver_report",
		Label:         "Deliver Report",
		Exposure:      sdk.ToolExposureModelOnly,
		Description:   "派发角色交付最终报告的唯一标准入口（底层委托 dispatch-report 完成加锁、原子写盘、父终端回执与 .sent 去重）。仅传单参数 content：1 字节至 1 MiB 的完整 UTF-8 报告正文；目标路径与父终端 ID 由宿主环境 DISPATCH_REPORT_PATH / DISPATCH_REPORT_PARENT 提供。",
		PromptSnippet: "Deliver the dispatched role's completion report via dispatch-report",
		PromptGuidelines: []string{
			"Use deliver_report with a single content argument = the complete UTF-8 report body (1 byte .. 1 MiB); it is the standard one-shot delivery entry for a dispatched role's final report.",
			"deliver_report: never pass a parent field and never send the report body through a shell command or hc send; the tool reads DISPATCH_REPORT_PATH/DISPATCH_REPORT_PARENT itself.",
		},
		Annotations: &sdk.ToolAnnotations{
			ReadOnlyHint:    boolPtr(false),
			DestructiveHint: boolPtr(false),
			OpenWorldHint:   boolPtr(false),
		},
		Parameters: sdk.Schema{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"content": map[string]any{
					"type":        "string",
					"description": "Complete UTF-8 report body (1 byte .. 1 MiB), written verbatim to the dispatch report file",
				},
			},
			"required": []string{"content"},
		},
		Execute: executeDeliverReport,
	}
}

// Extension is PiG's factory entry point.
func Extension() *sdk.Extension {
	e := sdk.New("deliver-report")
	e.RegisterTool(deliverReportToolDef())
	return e
}

type sdkCancelContext struct{ sdk.Context }

func (sdkCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (sdkCancelContext) Value(any) any               { return nil }

func executeDeliverReport(ctx sdk.Context, params map[string]any) (any, error) {
	reportPath := os.Getenv("DISPATCH_REPORT_PATH")
	parent := os.Getenv("DISPATCH_REPORT_PARENT")
	if reportPath == "" {
		return errorResult("deliver_report: DISPATCH_REPORT_PATH is unset (no dispatch-issued report file for this call)"), nil
	}
	if !reportAddrRe.MatchString(parent) {
		return errorResult(fmt.Sprintf("deliver_report: DISPATCH_REPORT_PARENT %q is unset or not a t[0-9a-z]+ terminal id", parent)), nil
	}
	if self := os.Getenv("HC_TERMINAL_ID"); self != "" && self == parent {
		return errorResult(fmt.Sprintf("deliver_report: DISPATCH_REPORT_PARENT %q equals own HC_TERMINAL_ID (self-notification loop)", parent)), nil
	}

	raw, ok := params["content"]
	if !ok {
		return errorResult("deliver_report: content is required"), nil
	}
	content, ok := raw.(string)
	if !ok {
		return errorResult("deliver_report: content must be a string"), nil
	}
	if len(content) == 0 {
		return errorResult(fmt.Sprintf("deliver_report: content is empty (1 byte .. %d bytes required)", maxReportBytes)), nil
	}
	if len(content) > maxReportBytes {
		return errorResult(fmt.Sprintf("deliver_report: content exceeds %d bytes (got %d)", maxReportBytes, len(content))), nil
	}
	if !utf8.ValidString(content) {
		return errorResult("deliver_report: content is not valid UTF-8"), nil
	}

	bin := findDispatchReportBin()
	if bin == "" {
		return errorResult(fmt.Sprintf("deliver_report: no executable dispatch-report found under %v", dispatchReportBins())), nil
	}

	rctx, cancel := context.WithTimeout(sdkCancelContext{ctx}, deliveryTimeout)
	defer cancel()

	cmd := exec.CommandContext(rctx, bin, parent)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = waitDelay
	cmd.Stdin = strings.NewReader(content)

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	out := strings.TrimRight(outBuf.String(), "\r\n")
	errOut := strings.TrimRight(errBuf.String(), "\r\n")
	var b strings.Builder
	if out != "" {
		b.WriteString(out)
	}
	if errOut != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(errOut)
	}
	if runErr != nil {
		if b.Len() == 0 {
			b.WriteString("deliver_report: " + runErr.Error())
		}
		return errorResult(b.String()), nil
	}
	if b.Len() == 0 {
		b.WriteString("deliver_report: delivered")
	}
	return textResult(b.String()), nil
}
