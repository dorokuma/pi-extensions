package main

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeTestRepo(t *testing.T, defaultDest string) (repoRoot string, hostedSrc string, magpieSrc string, fedScript string) {
	t.Helper()
	repoRoot = t.TempDir()
	hostedSrc = filepath.Join(repoRoot, "extensions", "auto-continue", "src", "auto-continue.ts")
	magpieSrc = filepath.Join(repoRoot, "extensions", "magpie-image", "src", "magpie-image.ts")
	fedScript = filepath.Join(repoRoot, "upstream-codegraph-install.sh")
	writeTestFile(t, hostedSrc, "export default function autoContinue() {}\n")
	writeTestFile(t, magpieSrc, "export default function magpieImage() {}\n")
	writeTestFile(t, fedScript, "#!/usr/bin/env bash\necho spy\n")

	reg := Registry{
		SchemaVersion:  1,
		DefaultDestDir: defaultDest,
		NeverWrite:     []string{"herdr-agent-state.ts"},
		Extensions: []Extension{
			{
				Name:     "auto-continue",
				Category: "hosted",
				DestFile: "auto-continue.ts",
				Authority: Authority{
					Kind:       "in-repo",
					SourcePath: &hostedSrc,
				},
			},
			{
				Name:     "magpie-image",
				Category: "hosted",
				DestFile: "magpie-image.ts",
				Authority: Authority{
					Kind:       "in-repo",
					SourcePath: &magpieSrc,
				},
			},
			{
				Name:     "codegraph-go",
				Category: "federated",
				DestFile: "codegraph-go.ts",
				Authority: Authority{
					Kind:           "host-repo-cascade",
					InstallScript:  &fedScript,
					InstallDestEnv: strPtr("PI_EXT_DEST"),
				},
			},
			{
				Name:     "pi-cache-stats",
				Category: "federated",
				DestFile: "cache-stats.ts",
				Authority: Authority{
					Kind:           "host-repo-cascade",
					InstallScript:  strPtr(filepath.Join(repoRoot, "missing-upstream-install.sh")),
					InstallDestEnv: strPtr("PI_EXT_DEST"),
				},
			},
			{
				Name:     "herdr-agent-state",
				Category: "external",
				DestFile: "herdr-agent-state.ts",
				ReadOnly: true,
				Authority: Authority{
					Kind: "out-of-band-herdr",
				},
			},
			{
				Name:      "auto-continue-go",
				Category:  "native",
				EntryKind: "go-module",
				DestName:  "auto-continue",
				Authority: Authority{
					Kind: "in-repo",
				},
			},
		},
	}

	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		t.Fatalf("marshal registry: %v", err)
	}
	writeTestFile(t, filepath.Join(repoRoot, "federated", "registry.json"), string(data))
	return repoRoot, hostedSrc, magpieSrc, fedScript
}

func strPtr(s string) *string { return &s }

func runApp(t *testing.T, repoRoot string, envMap map[string]string, runner func(string, string, string) ([]byte, error), args ...string) (int, string, string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	a := &app{
		repoRoot:  repoRoot,
		stdout:    &outBuf,
		stderr:    &errBuf,
		runScript: runner,
		getenv: func(k string) string {
			if envMap != nil {
				if v, ok := envMap[k]; ok {
					return v
				}
			}
			return ""
		},
	}
	rc := a.run(args)
	return rc, outBuf.String(), errBuf.String()
}

func trySymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks not supported in current environment: %v", err)
	}
}

func TestHostedIdempotentAndMtimePreserved(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, hostedSrc, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	rc, out, errOut := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "auto-continue")
	if rc != 0 {
		t.Fatalf("first install rc=%d stderr=%s", rc, errOut)
	}
	if !strings.Contains(out, "changed — installed") || !strings.Contains(out, "/reload") {
		t.Fatalf("unexpected first install output: %s", out)
	}

	destFile := filepath.Join(dest, "auto-continue.ts")
	sum := md5.Sum([]byte("export default function autoContinue() {}\n"))
	wantMD5 := hex.EncodeToString(sum[:])
	gotMD5, err := md5OfRegular(destFile)
	if err != nil || gotMD5 != wantMD5 {
		t.Fatalf("dest md5 = %q (%v), want %q", gotMD5, err, wantMD5)
	}

	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(destFile, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	beforeInfo, err := os.Stat(destFile)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	rc2, out2, _ := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "auto-continue")
	if rc2 != 0 {
		t.Fatalf("second install rc=%d", rc2)
	}
	if !strings.Contains(out2, "unchanged") || strings.Contains(out2, "/reload") {
		t.Fatalf("expected unchanged without /reload, got: %s", out2)
	}
	afterInfo, _ := os.Stat(destFile)
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("mtime changed on unchanged install: %v -> %v", beforeInfo.ModTime(), afterInfo.ModTime())
	}
	_ = hostedSrc
}

func TestHostedAndFederatedNativeGoTakeover(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, _, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	// Create native Go dir for auto-continue and stale .ts file.
	writeTestFile(t, filepath.Join(dest, "auto-continue", "go.mod"), "module example.com/ac\n")
	writeTestFile(t, filepath.Join(dest, "auto-continue.ts"), "stale\n")

	rc, out, errOut := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "auto-continue")
	if rc != 0 {
		t.Fatalf("hosted native takeover rc=%d err=%s", rc, errOut)
	}
	if !strings.Contains(out, "skipped — native Go extension active") || !strings.Contains(out, "removed stale") {
		t.Fatalf("unexpected output: %s", out)
	}
	if pathExistsOrSymlink(filepath.Join(dest, "auto-continue.ts")) {
		t.Fatal("stale auto-continue.ts was not removed")
	}

	// Positive control: federated without native Go calls cascade script.
	destPos := filepath.Join(t.TempDir(), "ext-pos")
	called := 0
	spy := func(script, envName, destFile string) ([]byte, error) {
		called++
		return []byte("changed: installed\n"), nil
	}
	rcPos, outPos, _ := runApp(t, repoRoot, env, spy, "--dest-dir", destPos, "codegraph-go")
	if rcPos != 0 || called != 1 || !strings.Contains(outPos, "/reload") {
		t.Fatalf("federated positive control failed: rc=%d called=%d out=%s", rcPos, called, outPos)
	}

	// Negative: federated with native Go skips cascade and heals stale .ts.
	writeTestFile(t, filepath.Join(destPos, "codegraph-go", "go.mod"), "module example.com/cg\n")
	writeTestFile(t, filepath.Join(destPos, "codegraph-go.ts"), "stale\n")
	called = 0
	rcNeg, outNeg, errNeg := runApp(t, repoRoot, env, spy, "--dest-dir", destPos, "codegraph-go")
	if rcNeg != 0 || called != 0 || strings.Contains(outNeg+errNeg, "WARN") {
		t.Fatalf("federated native skip failed: rc=%d called=%d out=%s err=%s", rcNeg, called, outNeg, errNeg)
	}
	if pathExistsOrSymlink(filepath.Join(destPos, "codegraph-go.ts")) {
		t.Fatal("stale codegraph-go.ts was not removed")
	}

	// Missing upstream script + native Go active: install skips with zero WARN, list/audit merges status.
	writeTestFile(t, filepath.Join(destPos, "cache-stats", "go.mod"), "module example.com/cs\n")
	rcMiss, outMiss, errMiss := runApp(t, repoRoot, env, nil, "--dest-dir", destPos, "pi-cache-stats")
	if rcMiss != 0 || strings.Contains(outMiss+errMiss, "WARN") || !strings.Contains(outMiss, "skipped") {
		t.Fatalf("missing upstream + native Go install failed: rc=%d out=%s err=%s", rcMiss, outMiss, errMiss)
	}
	_, listOut, _ := runApp(t, repoRoot, env, nil, "--list", "--dest-dir", destPos)
	if !strings.Contains(listOut, "missing (upstream script not found; native Go active at") {
		t.Fatalf("list did not merge missing+native status: %s", listOut)
	}
	_, auditOut, _ := runApp(t, repoRoot, env, nil, "--audit", "--dest-dir", destPos)
	if !strings.Contains(auditOut, "MISMATCH — missing (upstream script not found; native Go active at") {
		t.Fatalf("audit did not emit MISMATCH for merged status: %s", auditOut)
	}
}

func TestDirWithoutGoModAndDryRun(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, _, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	// Dir without go.mod must NOT trigger native Go takeover.
	if err := os.MkdirAll(filepath.Join(dest, "auto-continue"), 0o755); err != nil {
		t.Fatal(err)
	}
	rc, out, _ := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "auto-continue")
	if rc != 0 || !strings.Contains(out, "changed — installed") {
		t.Fatalf("expected normal install when go.mod absent, got rc=%d out=%s", rc, out)
	}

	// Dry-run must not remove stale .ts or invoke federated script.
	destDry := filepath.Join(t.TempDir(), "ext-dry")
	writeTestFile(t, filepath.Join(destDry, "auto-continue", "go.mod"), "module x\n")
	writeTestFile(t, filepath.Join(destDry, "auto-continue.ts"), "stale\n")
	called := 0
	spy := func(script, envName, destFile string) ([]byte, error) {
		called++
		return nil, nil
	}
	rcDry, outDry, _ := runApp(t, repoRoot, env, spy, "--dry-run", "--dest-dir", destDry, "auto-continue", "codegraph-go")
	if rcDry != 0 || called != 0 || !strings.Contains(outDry, "[dry-run]") || !pathExistsOrSymlink(filepath.Join(destDry, "auto-continue.ts")) {
		t.Fatalf("dry-run mutated state: rc=%d called=%d out=%s", rcDry, called, outDry)
	}
}

func TestAuditDriftSameMD5IsMismatch(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, hostedSrc, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	writeTestFile(t, filepath.Join(dest, "auto-continue", "go.mod"), "module x\n")
	srcBytes, err := os.ReadFile(hostedSrc)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dest, "auto-continue.ts"), string(srcBytes))

	rc, out, _ := runApp(t, repoRoot, env, nil, "--audit", "--dest-dir", dest)
	if rc != 0 {
		t.Fatalf("audit rc=%d", rc)
	}
	if !strings.Contains(out, "MISMATCH — DRIFT (stale .ts alongside native Go ext") {
		t.Fatalf("expected MISMATCH — DRIFT, got:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "MISMATCH — DRIFT") && strings.Contains(line, "MATCH — DRIFT") {
			t.Fatalf("audit emitted illegal MATCH — DRIFT: %s", line)
		}
	}
}

func TestNeverWriteThreeDefenseLayers(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, _, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	herdrDest := filepath.Join(dest, "herdr-agent-state.ts")
	writeTestFile(t, herdrDest, "original herdr content")

	// Layer 1: explicit install of external category fails.
	rc, _, errOut := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "herdr-agent-state")
	if rc != 1 || !strings.Contains(errOut, "refusing to install external/herdr-managed") {
		t.Fatalf("expected external refuse, rc=%d err=%s", rc, errOut)
	}

	// Tamper registry: change herdr-agent-state category to hosted (bypassing Layer 1).
	regPath := filepath.Join(repoRoot, "federated", "registry.json")
	raw, _ := os.ReadFile(regPath)
	var reg Registry
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	fakeSrc := filepath.Join(repoRoot, "fake-herdr.ts")
	writeTestFile(t, fakeSrc, "tampered")
	for i := range reg.Extensions {
		if reg.Extensions[i].Name == "herdr-agent-state" {
			reg.Extensions[i].Category = "hosted"
			reg.Extensions[i].Authority.Kind = "in-repo"
			reg.Extensions[i].Authority.SourcePath = &fakeSrc
		}
	}
	tampered, _ := json.Marshal(reg)
	writeTestFile(t, regPath, string(tampered))

	// Layer 2: --all filters out herdr-agent-state.ts via hardNeverWrite.
	rcAll, outAll, _ := runApp(t, repoRoot, env, func(string, string, string) ([]byte, error) {
		return nil, nil
	}, "--all", "--dest-dir", dest)
	if rcAll != 0 || strings.Contains(outAll, "herdr-agent-state") {
		t.Fatalf("--all leaked tampered neverWrite entry: rc=%d out=%s", rcAll, outAll)
	}
	got, _ := os.ReadFile(herdrDest)
	if string(got) != "original herdr content" {
		t.Fatal("herdr-agent-state.ts was modified under --all")
	}

	// Layer 3: explicit install is still blocked by refuseIfNeverWrite.
	rcExp, _, errExp := runApp(t, repoRoot, env, nil, "--dest-dir", dest, "herdr-agent-state")
	if rcExp != 1 || !strings.Contains(errExp, "refusing to write neverWrite target") {
		t.Fatalf("Layer 3 failed: rc=%d err=%s", rcExp, errExp)
	}
}

func TestZeroNodeDualAnchorsAndOverrides(t *testing.T) {
	base := t.TempDir()
	fakeHome := filepath.Join(base, "fake_home")
	fakeDest := filepath.Join(fakeHome, ".pig", "agent", "extensions")
	if err := os.MkdirAll(fakeDest, 0o755); err != nil {
		t.Fatal(err)
	}
	repoRoot, _, _, _ := makeTestRepo(t, fakeDest)
	env := map[string]string{
		"HOME":                     fakeHome,
		"PI_EXT_TEST_PATH_NO_NODE": "1",
	}

	// --all: skips magpie-image & federated, heals stale magpie-image.ts.
	writeTestFile(t, filepath.Join(fakeDest, "auto-continue", "go.mod"), "module x\n")
	writeTestFile(t, filepath.Join(fakeDest, "magpie-image.ts"), "stale\n")
	called := 0
	spy := func(script, envName, destFile string) ([]byte, error) {
		called++
		return nil, nil
	}
	rcAll, outAll, _ := runApp(t, repoRoot, env, spy, "--all")
	if rcAll != 0 || called != 0 || !strings.Contains(outAll, "skipped — zero-node host") || pathExistsOrSymlink(filepath.Join(fakeDest, "magpie-image.ts")) {
		t.Fatalf("zero-node --all failed: rc=%d called=%d out=%s", rcAll, called, outAll)
	}

	// Explicit install hosted & federated refused.
	for _, target := range []string{"magpie-image", "codegraph-go"} {
		rc, _, errOut := runApp(t, repoRoot, env, spy, target)
		if rc != 1 || !strings.Contains(errOut, "refusing to install TypeScript extension") {
			t.Fatalf("expected zero-node refuse for %s, rc=%d err=%s", target, rc, errOut)
		}
	}

	// Path equivalence bypasses: trailing slash, dotdot, env without HOME, PI_EXT_DEST_DIR.
	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{
			name: "trailing-slash",
			env:  env,
			args: []string{"--dest-dir", fakeDest + string(filepath.Separator), "magpie-image"},
		},
		{
			name: "dotdot",
			env:  env,
			args: []string{"--dest-dir", filepath.Join(fakeHome, ".pig", "agent", "..", "agent", "extensions"), "magpie-image"},
		},
		{
			name: "no-home-defaultDestDir-anchor",
			env:  map[string]string{"PI_EXT_TEST_PATH_NO_NODE": "1"},
			args: []string{"--dest-dir", fakeDest + string(filepath.Separator), "magpie-image"},
		},
		{
			name: "env-PI_EXT_DEST_DIR",
			env: map[string]string{
				"HOME":                     fakeHome,
				"PI_EXT_TEST_PATH_NO_NODE": "1",
				"PI_EXT_DEST_DIR":          fakeDest + string(filepath.Separator),
			},
			args: []string{"magpie-image"},
		},
	}
	for _, tc := range cases {
		rc, _, errOut := runApp(t, repoRoot, tc.env, nil, tc.args...)
		if rc != 1 || !strings.Contains(errOut, "refusing to install TypeScript extension") {
			t.Fatalf("bypass %s was not blocked: rc=%d err=%s", tc.name, rc, errOut)
		}
	}

	// Override with PI_EXT_ALLOW_ZERO_NODE_TS=1 succeeds.
	envAllow := map[string]string{
		"HOME":                      fakeHome,
		"PI_EXT_TEST_PATH_NO_NODE":  "1",
		"PI_EXT_ALLOW_ZERO_NODE_TS": "1",
	}
	rcOk, _, errOk := runApp(t, repoRoot, envAllow, nil, "magpie-image")
	if rcOk != 0 || !pathExistsOrSymlink(filepath.Join(fakeDest, "magpie-image.ts")) {
		t.Fatalf("override failed: rc=%d err=%s", rcOk, errOk)
	}

	// Explicit --dest-dir to another staging dir succeeds.
	otherDir := filepath.Join(base, "staging")
	rcOther, _, errOther := runApp(t, repoRoot, env, nil, "--dest-dir", otherDir, "magpie-image")
	if rcOther != 0 || !pathExistsOrSymlink(filepath.Join(otherDir, "magpie-image.ts")) {
		t.Fatalf("staging dir install failed: rc=%d err=%s", rcOther, errOther)
	}
}

func TestZeroNodeSymlinkedHomeBypass(t *testing.T) {
	base := t.TempDir()
	fakeHome := filepath.Join(base, "real_home")
	fakeDest := filepath.Join(fakeHome, ".pig", "agent", "extensions")
	if err := os.MkdirAll(fakeDest, 0o755); err != nil {
		t.Fatal(err)
	}
	symHome := filepath.Join(base, "sym_home")
	trySymlinkOrSkip(t, fakeHome, symHome)

	repoRoot, _, _, _ := makeTestRepo(t, filepath.Join(base, "unrelated-default"))
	env := map[string]string{
		"HOME":                     symHome,
		"PI_EXT_TEST_PATH_NO_NODE": "1",
	}
	rc, _, errOut := runApp(t, repoRoot, env, nil, "--dest-dir", fakeDest, "magpie-image")
	if rc != 1 || !strings.Contains(errOut, "refusing to install TypeScript extension") {
		t.Fatalf("symlinked HOME bypass not blocked: rc=%d err=%s", rc, errOut)
	}
}

func TestAuditUnregisteredKindsAndUpstreamFailureWarn(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "ext")
	repoRoot, _, _, _ := makeTestRepo(t, dest)
	env := map[string]string{"PI_EXT_ALLOW_ZERO_NODE_TS": "1"}

	// Create unregistered entries across categories.
	writeTestFile(t, filepath.Join(dest, "rogue.ts"), "x")
	writeTestFile(t, filepath.Join(dest, "no-tables.ts.bak-2026"), "bak")
	writeTestFile(t, filepath.Join(dest, "notes.txt"), "txt")
	writeTestFile(t, filepath.Join(dest, "__tests__", "unit.ts"), "test")
	writeTestFile(t, filepath.Join(dest, "custom", "nested.TS"), "nested")
	writeTestFile(t, filepath.Join(dest, "custom", "data.json"), "{}")

	rc, out, _ := runApp(t, repoRoot, env, nil, "--audit", "--dest-dir", dest)
	if rc != 0 {
		t.Fatalf("audit rc=%d", rc)
	}
	for _, want := range []string{
		"other *.ts",
		"historical backup",
		"other-file",
		"__tests__ dir",
		"__tests__ file",
		"nested *.ts",
		"dir [merged: dir=1 + __tests__ dir=1]: 2",
		"other [merged: other-file=1 + other=0]: 1",
		"nested non-.ts not listed: 1",
		"unregistered *.ts in dest-dir: rogue.ts custom/nested.TS",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("audit missing %q in output:\n%s", want, out)
		}
	}

	// Federated script failure is tolerated with WARN SUMMARY and exit 0.
	failRunner := func(string, string, string) ([]byte, error) {
		return []byte("boom"), errors.New("exit status 2")
	}
	rcFed, outFed, errFed := runApp(t, repoRoot, env, failRunner, "--dest-dir", dest, "codegraph-go")
	if rcFed != 0 || !strings.Contains(outFed, "WARN SUMMARY (1)") || !strings.Contains(errFed, "upstream install.sh failed") {
		t.Fatalf("federated failure handling wrong: rc=%d out=%s err=%s", rcFed, outFed, errFed)
	}
}

func TestRealRegistryInvariants(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	repoRoot := ""
	cur := wd
	for i := 0; i < 6; i++ {
		cand := filepath.Join(cur, "federated", "registry.json")
		if isRegularNoFollow(cand) {
			repoRoot = cur
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	if repoRoot == "" {
		t.Fatalf("could not locate repository root containing federated/registry.json from %s", wd)
	}

	regPath := filepath.Join(repoRoot, "federated", "registry.json")
	regRaw, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read real registry: %v", err)
	}
	if strings.Contains(string(regRaw), "/root/") {
		t.Fatalf("federated/registry.json still contains hardcoded /root/ path")
	}
	reg, err := loadRegistry(regPath)
	if err != nil {
		t.Fatalf("load real registry: %v", err)
	}

	hasHerdrNeverWrite := false
	for _, nw := range reg.NeverWrite {
		if nw == "herdr-agent-state.ts" {
			hasHerdrNeverWrite = true
			break
		}
	}
	if !hasHerdrNeverWrite {
		t.Fatalf("registry neverWrite %v missing %q", reg.NeverWrite, "herdr-agent-state.ts")
	}

	hostedCount := 0
	nativeCount := 0
	nativeDestNames := make(map[string]bool)
	for _, ext := range reg.Extensions {
		switch ext.effectiveCategory() {
		case "hosted":
			hostedCount++
			raw := ext.Authority.sourcePath()
			if raw == "" {
				t.Errorf("hosted %q: empty authority.sourcePath", ext.Name)
				continue
			}
			rel := raw
			if strings.HasPrefix(raw, legacyRepoRoot) {
				rel = filepath.FromSlash(strings.TrimPrefix(raw, legacyRepoRoot))
			} else if filepath.IsAbs(raw) {
				t.Errorf("hosted %q: unexpected absolute sourcePath %q (expected prefix %q)", ext.Name, raw, legacyRepoRoot)
				continue
			}
			inRepo := filepath.Join(repoRoot, rel)
			if !isRegularNoFollow(inRepo) {
				t.Errorf("hosted %q: sourcePath missing in repo: %s", ext.Name, inRepo)
			}
		case "native":
			nativeCount++
			destName := ext.effectiveDestName()
			nativeDestNames[destName] = true
			goMod := filepath.Join(repoRoot, "go", destName, "go.mod")
			if !isRegularNoFollow(goMod) {
				t.Errorf("native %q (destName=%q): missing go.mod at %s", ext.Name, destName, goMod)
			}
		}
	}
	if hostedCount == 0 {
		t.Fatal("expected at least one hosted entry in real registry.json")
	}
	if nativeCount == 0 {
		t.Fatal("expected at least one native entry in real registry.json")
	}

	retiredComponents := parseMakefileRetiredComponents(t, filepath.Join(repoRoot, "go", "Makefile"))
	nonExtensionDirs := map[string]bool{
		"pigsdk":               true,
		"verifier-expect-fail": true,
	}
	goModPaths, err := filepath.Glob(filepath.Join(repoRoot, "go", "*", "go.mod"))
	if err != nil {
		t.Fatalf("glob go/*/go.mod: %v", err)
	}
	if len(goModPaths) == 0 {
		t.Fatalf("expected at least one go/*/go.mod under %s", repoRoot)
	}
	for _, goMod := range goModPaths {
		dirName := filepath.Base(filepath.Dir(goMod))
		if retiredComponents[dirName] || nonExtensionDirs[dirName] {
			continue
		}
		if !nativeDestNames[dirName] {
			t.Errorf("active Go extension directory go/%s is missing a matching native entry (destName=%q) in federated/registry.json", dirName, dirName)
		}
	}
}

func parseMakefileRetiredComponents(t *testing.T, makefilePath string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(makefilePath)
	if err != nil {
		t.Fatalf("read %s: %v", makefilePath, err)
	}
	retired := make(map[string]bool)
	found := false
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "RETIRED_COMPONENTS") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx < 0 {
			continue
		}
		found = true
		val := line[idx+1:]
		for strings.HasSuffix(strings.TrimRight(val, " \t"), "\\") && i+1 < len(lines) {
			val = strings.TrimSuffix(strings.TrimRight(val, " \t"), "\\")
			i++
			val += " " + lines[i]
		}
		if hash := strings.IndexByte(val, '#'); hash >= 0 {
			val = val[:hash]
		}
		for _, name := range strings.Fields(val) {
			retired[name] = true
		}
		break
	}
	if !found {
		t.Fatalf("RETIRED_COMPONENTS not found in %s", makefilePath)
	}
	return retired
}

func TestInstallShFreshCloneWithoutPigsdk(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go toolchain unavailable: %v", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	if !isRegularNoFollow(filepath.Join(repoRoot, "install.sh")) {
		t.Fatalf("could not locate install.sh under %s", repoRoot)
	}

	tmp := t.TempDir()
	cloneRoot := filepath.Join(tmp, "clone")
	copyRepoFile := func(rel string) {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		writeTestFile(t, filepath.Join(cloneRoot, rel), string(data))
	}
	copyRepoFile("install.sh")
	copyRepoFile(filepath.Join("federated", "registry.json"))
	copyRepoFile(filepath.Join("go", "go.mod"))
	copyRepoFile(filepath.Join("go", "go.work"))

	cmdFiles, err := filepath.Glob(filepath.Join(repoRoot, "go", "cmd", "pi-ext-install", "*.go"))
	if err != nil || len(cmdFiles) == 0 {
		t.Fatalf("glob cmd/pi-ext-install/*.go: %v", err)
	}
	for _, f := range cmdFiles {
		if !strings.HasSuffix(f, "_test.go") {
			copyRepoFile(filepath.Join("go", "cmd", "pi-ext-install", filepath.Base(f)))
		}
	}
	trySymlinkOrSkip(t, filepath.Join(repoRoot, "extensions"), filepath.Join(cloneRoot, "extensions"))
	goEntries, err := os.ReadDir(filepath.Join(repoRoot, "go"))
	if err != nil {
		t.Fatalf("readdir go: %v", err)
	}
	for _, ent := range goEntries {
		switch ent.Name() {
		case "pigsdk", "bin", "cmd", "go.mod", "go.work":
			continue
		}
		if ent.IsDir() {
			trySymlinkOrSkip(t, filepath.Join(repoRoot, "go", ent.Name()), filepath.Join(cloneRoot, "go", ent.Name()))
		}
	}

	var pathDirs []string
	for i, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if !pathExistsOrSymlink(filepath.Join(dir, "pi-ext-install")) {
			pathDirs = append(pathDirs, dir)
			continue
		}
		filteredDir := filepath.Join(tmp, fmt.Sprintf("path-%d", i))
		if err := os.MkdirAll(filteredDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filteredDir, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.Name() != "pi-ext-install" {
				trySymlinkOrSkip(t, filepath.Join(dir, ent.Name()), filepath.Join(filteredDir, ent.Name()))
			}
		}
		pathDirs = append(pathDirs, filteredDir)
	}

	var cleanEnv []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GOWORK=") ||
			strings.HasPrefix(kv, "PI_EXT_INSTALL_BIN=") ||
			strings.HasPrefix(kv, "PI_EXT_REPO_ROOT=") ||
			strings.HasPrefix(kv, "PI_EXT_DEST_DIR=") ||
			strings.HasPrefix(kv, "PATH=") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	cleanEnv = append(cleanEnv,
		"PATH="+strings.Join(pathDirs, string(os.PathListSeparator)),
		"PI_EXT_DEST_DIR="+filepath.Join(tmp, "dest"),
	)

	cmd := exec.Command("bash", "install.sh", "--list")
	cmd.Dir = cloneRoot
	cmd.Env = cleanEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh-clone bash install.sh --list failed (%v):\n%s", err, out)
	}
	if !strings.Contains(string(out), "federated pi-extensions registry:") || !strings.Contains(string(out), "auto-continue") {
		t.Fatalf("unexpected install.sh --list output:\n%s", out)
	}
}

func TestNonRootHomeAndWorkspacePathResolution(t *testing.T) {
	base := t.TempDir()
	aliceHome := filepath.Join(base, "home", "alice")
	aliceWS := filepath.Join(aliceHome, "src")
	repoRoot := filepath.Join(aliceWS, "pi-extensions")
	siblingScript := filepath.Join(aliceWS, "codegraph-go", "integrations", "pi", "install.sh")
	hostedRel := "extensions/auto-continue/src/auto-continue.ts"
	hostedFile := filepath.Join(repoRoot, filepath.FromSlash(hostedRel))
	fedRel := "../codegraph-go/integrations/pi/install.sh"
	legacySibling := "/root/workspace/pi-cache-stats/integrations/pi/install.sh"

	siblingCacheScript := filepath.Join(aliceWS, "pi-cache-stats", "integrations", "pi", "install.sh")
	writeTestFile(t, hostedFile, "export default function ac() {}\n")
	writeTestFile(t, siblingScript, "#!/usr/bin/env bash\necho ok\n")
	writeTestFile(t, siblingCacheScript, "#!/usr/bin/env bash\necho ok\n")

	reg := Registry{
		SchemaVersion:  1,
		DefaultDestDir: "~/.pig/agent/extensions",
		SettingsJSON:   "~/.pig/agent/settings.json",
		NeverWrite:     []string{"herdr-agent-state.ts"},
		Extensions: []Extension{
			{
				Name:       "auto-continue",
				Category:   "hosted",
				DestFile:   "auto-continue.ts",
				TargetPath: "~/.pig/agent/extensions/auto-continue.ts",
				Authority:  Authority{Kind: "in-repo", SourcePath: &hostedRel},
			},
			{
				Name:       "codegraph-go",
				Category:   "federated",
				DestFile:   "codegraph-go.ts",
				TargetPath: "~/.pig/agent/extensions/codegraph-go.ts",
				Authority: Authority{
					Kind:           "host-repo-cascade",
					InstallScript:  &fedRel,
					InstallDestEnv: strPtr("PI_EXT_DEST"),
				},
			},
			{
				Name:       "pi-cache-stats",
				Category:   "federated",
				DestFile:   "cache-stats.ts",
				TargetPath: "~/.pig/agent/extensions/cache-stats.ts",
				Authority: Authority{
					Kind:           "host-repo-cascade",
					InstallScript:  &legacySibling,
					InstallDestEnv: strPtr("PI_EXT_DEST"),
				},
			},
		},
	}
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repoRoot, "federated", "registry.json"), string(data))

	env := map[string]string{
		"HOME":                     aliceHome,
		"PI_EXT_TEST_PATH_NO_NODE": "1",
	}

	rcList, outList, errList := runApp(t, repoRoot, env, nil, "--list")
	if rcList != 0 || strings.Contains(outList+errList, "/root/") {
		t.Fatalf("non-root --list leaked /root/ or failed (rc=%d):\nout=%s\nerr=%s", rcList, outList, errList)
	}
	if !strings.Contains(outList, filepath.Join(aliceHome, ".pig", "agent", "extensions")) {
		t.Fatalf("expected alice dest-dir in --list, got:\n%s", outList)
	}

	rcAudit, outAudit, errAudit := runApp(t, repoRoot, env, nil, "--audit")
	if rcAudit != 0 || strings.Contains(outAudit+errAudit, "/root/") {
		t.Fatalf("non-root --audit leaked /root/ or failed (rc=%d):\nout=%s\nerr=%s", rcAudit, outAudit, errAudit)
	}
	if !strings.Contains(outAudit, "present ("+siblingScript+")") {
		t.Fatalf("expected sibling script resolved to %s, got:\n%s", siblingScript, outAudit)
	}

	// Verify ~/.pig/agent/extensions defaultDestDir expansion protects alice's dest-dir under zero-node.
	aliceDest := filepath.Join(aliceHome, ".pig", "agent", "extensions")
	rcZero, _, errZero := runApp(t, repoRoot, env, nil, "--dest-dir", aliceDest+"/", "auto-continue")
	if rcZero != 1 || !strings.Contains(errZero, "refusing to install TypeScript extension") {
		t.Fatalf("expected ~/ defaultDestDir anchor to protect alice dest-dir: rc=%d err=%s", rcZero, errZero)
	}

	// Verify .wt/<repo>/<slug> worktree layout prioritizes aliceWS over any same-named
	// branch directory under .wt/<repo>/, works across symlinks into .wt, and handles --repo-root . / PI_EXT_REPO_ROOT=.
	wtRepo := filepath.Join(aliceWS, ".wt", "pi-extensions", "fix-non-root")
	decoyBranchScript := filepath.Join(aliceWS, ".wt", "pi-extensions", "codegraph-go", "integrations", "pi", "install.sh")
	writeTestFile(t, decoyBranchScript, "#!/usr/bin/env bash\necho decoy\n")
	writeTestFile(t, filepath.Join(wtRepo, filepath.FromSlash(hostedRel)), "export default function ac() {}\n")
	writeTestFile(t, filepath.Join(wtRepo, "federated", "registry.json"), string(data))

	if got := resolveWorkspacePath(fedRel, wtRepo); got != siblingScript {
		t.Fatalf("worktree resolveWorkspacePath = %q, want %q (must not be hijacked by %q)", got, siblingScript, decoyBranchScript)
	}
	wtLink := filepath.Join(base, "wt-link")
	trySymlinkOrSkip(t, wtRepo, wtLink)
	if got := resolveWorkspacePath(fedRel, wtLink); got != siblingScript {
		t.Fatalf("symlinked worktree resolveWorkspacePath = %q, want %q", got, siblingScript)
	}

	// External symlink pointing to a normal <ws>/<repo> checkout must resolve sibling repos
	// against the real enclosing workspace (rp1 = aliceWS), never the symlink's lexical parent.
	checkoutLink := filepath.Join(base, "pi-link")
	decoyParentScript := filepath.Join(base, "codegraph-go", "integrations", "pi", "install.sh")
	writeTestFile(t, decoyParentScript, "#!/usr/bin/env bash\necho wrong-parent\n")
	trySymlinkOrSkip(t, repoRoot, checkoutLink)
	if got := resolveWorkspacePath(fedRel, checkoutLink); got != siblingScript {
		t.Fatalf("symlinked checkout resolveWorkspacePath = %q, want %q (got lexical parent %q)", got, siblingScript, decoyParentScript)
	}

	t.Chdir(wtRepo)
	rcDot, outDot, errDot := runApp(t, "", map[string]string{
		"HOME":                     aliceHome,
		"PI_EXT_REPO_ROOT":         ".",
		"PI_EXT_TEST_PATH_NO_NODE": "1",
	}, nil, "--repo-root", ".", "--audit")
	if rcDot != 0 || strings.Contains(outDot+errDot, "/root/") || !strings.Contains(outDot, "present ("+siblingScript+")") {
		t.Fatalf("--repo-root . inside .wt worktree failed (rc=%d):\nout=%s\nerr=%s", rcDot, outDot, errDot)
	}
}

func TestRegistryNeverWriteEnforcedWithHardNeverWrite(t *testing.T) {
	reg := &Registry{
		SchemaVersion: 1,
		NeverWrite:    []string{"custom-protected.ts"},
		Extensions: []Extension{
			{Name: "custom-protected", Category: "hosted", Managed: "this-repo", DestFile: "custom-protected.ts"},
			{Name: "herdr-agent-state", Category: "hosted", Managed: "this-repo", DestFile: "herdr-agent-state.ts"},
			{Name: "normal-ext", Category: "hosted", Managed: "this-repo", DestFile: "normal-ext.ts"},
		},
	}

	if !reg.isNeverWrite("custom-protected.ts") {
		t.Fatal("reg.isNeverWrite must honour r.NeverWrite entries")
	}
	if !reg.isNeverWrite("/some/dir/custom-protected.ts") {
		t.Fatal("reg.isNeverWrite must also match basename of r.NeverWrite entries")
	}
	if !reg.isNeverWrite("herdr-agent-state.ts") {
		t.Fatal("reg.isNeverWrite must still enforce hardNeverWrite even when not repeated in JSON")
	}
	if reg.isNeverWrite("normal-ext.ts") {
		t.Fatal("normal-ext.ts must not be blocked")
	}

	installable := reg.installableExtensions()
	if len(installable) != 1 || installable[0].Name != "normal-ext" {
		t.Fatalf("installableExtensions() = %+v, want only normal-ext", installable)
	}

	// Verify app.refuseIfNeverWrite rejects custom-protected.ts from r.NeverWrite.
	var errOut bytes.Buffer
	a := &app{reg: reg, stderr: &errOut}
	if err := a.refuseIfNeverWrite("custom-protected.ts"); err == nil {
		t.Fatal("refuseIfNeverWrite must block entries from r.NeverWrite")
	}
	if err := a.refuseIfNeverWrite("normal-ext.ts"); err != nil {
		t.Fatalf("refuseIfNeverWrite unexpectedly blocked normal-ext.ts: %v", err)
	}
}
