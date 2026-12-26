package main

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const progName = "install.sh"

// hardNeverWrite mirrors registry.neverWrite as a defense-in-depth hardcoded denylist.
var hardNeverWrite = []string{"herdr-agent-state.ts"}

// Registry models federated/registry.json.
type Registry struct {
	SchemaVersion  int         `json:"schemaVersion"`
	DefaultDestDir string      `json:"defaultDestDir"`
	SettingsJSON   string      `json:"settingsJson"`
	NeverWrite     []string    `json:"neverWrite"`
	Extensions     []Extension `json:"extensions"`
}

// Extension represents a single registered extension entry.
type Extension struct {
	Name       string    `json:"name"`
	Category   string    `json:"category"`
	Managed    string    `json:"managed"`
	EntryKind  string    `json:"entryKind,omitempty"`
	DestFile   string    `json:"destFile,omitempty"`
	DestName   string    `json:"destName,omitempty"`
	TargetPath string    `json:"targetPath,omitempty"`
	DeployedAs *string   `json:"deployedAs,omitempty"`
	ReadOnly   bool      `json:"readOnly,omitempty"`
	Note       string    `json:"note,omitempty"`
	Authority  Authority `json:"authority"`
}

// Authority describes the authoritative source for an extension.
type Authority struct {
	Kind           string  `json:"kind"`
	SourcePath     *string `json:"sourcePath"`
	HostRepo       *string `json:"hostRepo"`
	InstallScript  *string `json:"installScript"`
	InstallDestEnv *string `json:"installDestEnv"`
}

func (a Authority) sourcePath() string {
	if a.SourcePath == nil {
		return ""
	}
	return *a.SourcePath
}

const (
	legacyWorkspacePrefix = "/root/workspace/"
	legacyRepoRoot        = "/root/workspace/pi-extensions/"
)

// expandHome expands a leading "~" or "~/" against home. Returns "" when raw
// requires home expansion (~ or ~/) and home is empty so callers never treat
// literal "~" as a relative directory under cwd.
func expandHome(raw, home string) string {
	if raw == "" {
		return ""
	}
	home = strings.TrimSpace(home)
	if raw == "~" {
		if home == "" {
			return ""
		}
		return filepath.Clean(home)
	}
	if strings.HasPrefix(raw, "~/") {
		if home == "" {
			return ""
		}
		return filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(raw, "~/")))
	}
	return raw
}

// workspaceRootOf derives the parent workspace directory holding sibling repos
// (recognizing both standard <ws>/<repo> checkouts and <ws>/.wt/<repo>/<slug>
// worktrees, resolving symlinks on clean first and falling back to lexical
// traversal only when clean does not exist on disk).
func workspaceRootOf(repoRoot string) string {
	clean := filepath.Clean(repoRoot)
	if clean != "" && !isAbsPath(clean) {
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
	}
	if realClean, err := filepath.EvalSymlinks(clean); err == nil {
		rp1 := filepath.Dir(realClean)
		rp2 := filepath.Dir(rp1)
		if filepath.Base(rp2) == ".wt" {
			return filepath.Dir(rp2)
		}
		return rp1
	}
	p1 := filepath.Dir(clean)
	p2 := filepath.Dir(p1)
	if filepath.Base(p2) == ".wt" {
		return filepath.Dir(p2)
	}
	return p1
}

// resolveWorkspacePath resolves portable repo-relative paths, "../<sibling>/..."
// workspace-relative paths, and legacy "/root/workspace/..." paths against
// repoRoot and its enclosing workspace directory.
func resolveWorkspacePath(raw, repoRoot string) string {
	if raw == "" || repoRoot == "" {
		return raw
	}
	repoClean := filepath.Clean(repoRoot)
	if !isAbsPath(repoClean) {
		if abs, err := filepath.Abs(repoClean); err == nil {
			repoClean = abs
		}
	}
	wsRoot := workspaceRootOf(repoClean)

	if !isAbsPath(raw) {
		if raw == ".." || strings.HasPrefix(raw, "../") {
			trimmed := strings.TrimPrefix(strings.TrimPrefix(raw, ".."), "/")
			wsCand := filepath.Clean(filepath.Join(wsRoot, filepath.FromSlash(trimmed)))
			if wsRoot != filepath.Dir(repoClean) {
				// Inside a .wt/<repo>/<slug> worktree, always prioritize the
				// enclosing workspace root so a branch directory under .wt/<repo>/
				// with the same name as a sibling repo can never hijack ../<sibling>.
				return wsCand
			}
			direct := filepath.Clean(filepath.Join(repoClean, filepath.FromSlash(raw)))
			if pathExistsOrSymlink(direct) {
				return direct
			}
			return wsCand
		}
		return filepath.Clean(filepath.Join(repoClean, filepath.FromSlash(raw)))
	}

	if strings.HasPrefix(raw, legacyRepoRoot) {
		rel := filepath.FromSlash(strings.TrimPrefix(raw, legacyRepoRoot))
		cand := filepath.Join(repoClean, rel)
		if pathExistsOrSymlink(cand) || !pathExistsOrSymlink(raw) {
			return cand
		}
		return raw
	}

	if strings.HasPrefix(raw, legacyWorkspacePrefix) {
		rel := filepath.FromSlash(strings.TrimPrefix(raw, legacyWorkspacePrefix))
		cand := filepath.Join(wsRoot, rel)
		if pathExistsOrSymlink(cand) || !pathExistsOrSymlink(raw) {
			return cand
		}
		return raw
	}

	return raw
}

// resolveSourcePath preserves the existing helper entry point as an alias of
// resolveWorkspacePath.
func resolveSourcePath(raw, repoRoot string) string {
	return resolveWorkspacePath(raw, repoRoot)
}

func (a Authority) installScript() string {
	if a.InstallScript == nil {
		return ""
	}
	return *a.InstallScript
}

func (a Authority) installDestEnv() string {
	if a.InstallDestEnv == nil {
		return ""
	}
	return *a.InstallDestEnv
}

func (e Extension) effectiveCategory() string {
	if e.Category == "" {
		return "hosted"
	}
	return e.Category
}

func (e Extension) effectiveDestName() string {
	if e.DestName != "" {
		return e.DestName
	}
	return e.Name
}

func loadRegistry(path string) (*Registry, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("registry not found: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read registry: %s: %w", path, err)
	}
	var reg Registry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("registry is not valid JSON: %s", path)
	}
	return &reg, nil
}

func (r *Registry) find(name string) (*Extension, bool) {
	for i := range r.Extensions {
		if r.Extensions[i].Name == name {
			return &r.Extensions[i], true
		}
	}
	return nil, false
}

func (r *Registry) registeredDestNames() map[string]struct{} {
	set := make(map[string]struct{}, len(r.Extensions))
	for _, ext := range r.Extensions {
		if ext.DestFile != "" {
			set[ext.DestFile] = struct{}{}
		} else if ext.DestName != "" {
			set[ext.DestName] = struct{}{}
		}
	}
	return set
}

// neverWriteSet returns the merged denylist from both the hardcoded defense-in-depth
// list and the registry's JSON `neverWrite` field. Nil-safe on receiver.
func (r *Registry) neverWriteSet() map[string]struct{} {
	size := len(hardNeverWrite)
	if r != nil {
		size += len(r.NeverWrite)
	}
	deny := make(map[string]struct{}, size)
	for _, f := range hardNeverWrite {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			deny[trimmed] = struct{}{}
		}
	}
	if r != nil {
		for _, f := range r.NeverWrite {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				deny[trimmed] = struct{}{}
			}
		}
	}
	return deny
}

// isNeverWrite reports whether destFile (or its basename) is protected by either
// hardNeverWrite or the registry's configured neverWrite list.
func (r *Registry) isNeverWrite(destFile string) bool {
	if destFile == "" {
		return false
	}
	deny := r.neverWriteSet()
	if _, blocked := deny[destFile]; blocked {
		return true
	}
	if _, blocked := deny[filepath.Base(destFile)]; blocked {
		return true
	}
	return false
}

// installableExtensions returns hosted/federated entries filtered against both
// hardNeverWrite and r.NeverWrite by destFile.
func (r *Registry) installableExtensions() []Extension {
	seen := make(map[string]struct{}, len(r.Extensions))
	out := make([]Extension, 0, len(r.Extensions))
	for _, ext := range r.Extensions {
		cat := ext.effectiveCategory()
		if cat != "hosted" && cat != "federated" {
			continue
		}
		if r.isNeverWrite(ext.DestFile) {
			continue
		}
		if _, dup := seen[ext.Name]; dup {
			continue
		}
		seen[ext.Name] = struct{}{}
		out = append(out, ext)
	}
	return out
}

func isNeverWrite(destFile string) bool {
	return (*Registry)(nil).isNeverWrite(destFile)
}

// md5OfRegular computes hex MD5 only on regular non-symlink files (lstat guard prevents FIFO/device hangs).
func md5OfRegular(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func filePermsOctal(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "(err)"
	}
	return fmt.Sprintf("%o", info.Mode().Perm())
}

// realpathMissing mirrors GNU `realpath -m`: resolves symlinks on the longest
// existing ancestor and lexically cleans any trailing missing segments.
func realpathMissing(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func pathExistsOrSymlink(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isRegularNoFollow(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func isAbsPath(p string) bool {
	if p == "" {
		return false
	}
	return filepath.IsAbs(p) || strings.HasPrefix(p, "/")
}
