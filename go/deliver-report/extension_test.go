package deliverreport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestExtensionRegistersDeliverReport(t *testing.T) {
	ext := Extension()
	if ext == nil || ext.Name() != "deliver-report" {
		t.Fatalf("unexpected Extension(): %v", ext)
	}
	def := deliverReportToolDef()
	if def.Name != "deliver_report" {
		t.Fatalf("expected tool deliver_report, got %q", def.Name)
	}
	if def.Exposure != sdk.ToolExposureModelOnly {
		t.Fatalf("expected exposure model-only, got %q", def.Exposure)
	}
}

func TestExecuteDeliverReportValidation(t *testing.T) {
	t.Setenv("DISPATCH_REPORT_PATH", "")
	t.Setenv("DISPATCH_REPORT_PARENT", "t9")
	res, err := executeDeliverReport(sdk.Context{}, map[string]any{"content": "ok"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	tr, ok := res.(toolResult)
	if !ok || !tr.IsError || !strings.Contains(tr.Content[0].Text, "DISPATCH_REPORT_PATH") {
		t.Fatalf("unexpected result: %+v", res)
	}

	t.Setenv("DISPATCH_REPORT_PATH", "/tmp/herdr-role-reports/test/report.md")
	res, err = executeDeliverReport(sdk.Context{}, map[string]any{"content": ""})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	tr = res.(toolResult)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "empty") {
		t.Fatalf("expected empty content error, got %+v", tr)
	}
}

func TestExecuteDeliverReportStubBinary(t *testing.T) {
	tmp := t.TempDir()
	stub := filepath.Join(tmp, "dispatch-report")
	outFile := filepath.Join(tmp, "captured.txt")
	script := "#!/bin/sh\necho \"parent=$1\" > " + outFile + "\ncat >> " + outFile + "\necho \"dispatch-report: status=delivered path=/tmp/herdr-role-reports/x/report.md bytes=4 sha256=dead parent=$1\"\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	orig := dispatchReportBins
	dispatchReportBins = func() []string { return []string{stub} }
	t.Cleanup(func() { dispatchReportBins = orig })

	t.Setenv("DISPATCH_REPORT_PATH", "/tmp/herdr-role-reports/x/report.md")
	t.Setenv("DISPATCH_REPORT_PARENT", "t9a")
	t.Setenv("HC_TERMINAL_ID", "t9b")

	res, err := executeDeliverReport(sdk.Context{}, map[string]any{"content": "body"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	tr := res.(toolResult)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "status=delivered") {
		t.Fatalf("expected success receipt, got %+v", tr)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "parent=t9a\nbody" {
		t.Fatalf("unexpected stub capture: %q", string(got))
	}
}
