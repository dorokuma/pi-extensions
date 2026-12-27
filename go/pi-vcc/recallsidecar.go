package pivcc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Only a watermark is persisted. Neither session contents, paths, nor IDs are
// serialized: the canonical absolute path is represented by its SHA-256.
type recallSidecarDoc struct {
	Version           int    `json:"version"`
	SessionFileSHA256 string `json:"sessionFileSha256"`
	Pending           bool   `json:"pending"`
	Injections        int    `json:"injections"`
}

func recallKey(sessionFile, sessionID string) (key, file string, err error) {
	if sessionFile != "" {
		file, err = filepath.Abs(sessionFile)
		if err != nil {
			return "", "", err
		}
		file = filepath.Clean(file)
		return "file:" + file, file, nil
	}
	if sessionID != "" {
		return "id:" + sessionID, "", nil
	}
	return "mem:default", "", nil
}

func recallFileHash(file string) string {
	h := sha256.Sum256([]byte(file))
	return hex.EncodeToString(h[:])
}

func recallSidecarPath(file string) string {
	return filepath.Join(AgentDir(), "state", "pi-vcc", "recall-pending", recallFileHash(file)+".json")
}

// Check every directory component, including AgentDir's ancestors, rather
// than letting MkdirAll silently follow a symlink. Newly created dirs are 0700.
func privateRecallDir(dir string, create bool) error {
	parent := filepath.Dir(dir)
	if parent != dir {
		if err := privateRecallDir(parent, create); err != nil {
			return err
		}
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe recall sidecar directory")
	}
	return nil
}

func checkRecallFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe recall sidecar file")
	}
	return nil
}

func writeRecallSidecar(file string, injections int) error {
	path := recallSidecarPath(file)
	if err := privateRecallDir(filepath.Dir(path), true); err != nil {
		return err
	}
	if err := checkRecallFile(path); err != nil {
		return err
	}
	data, err := json.Marshal(recallSidecarDoc{Version: 1, SessionFileSHA256: recallFileHash(file), Pending: true, Injections: injections})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readRecallSidecar(file string) (*sessionRecallState, error) {
	path := recallSidecarPath(file)
	if err := privateRecallDir(filepath.Dir(path), false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if err := checkRecallFile(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc recallSidecarDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Version != 1 || doc.SessionFileSHA256 != recallFileHash(file) || !doc.Pending || doc.Injections < 0 || doc.Injections > MaxPostCompactReminderInjections {
		return nil, fmt.Errorf("invalid recall sidecar watermark")
	}
	return &sessionRecallState{injections: doc.Injections}, nil
}

func removeRecallSidecar(file string) error {
	path := recallSidecarPath(file)
	if err := privateRecallDir(filepath.Dir(path), false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := checkRecallFile(path); err != nil {
		return err
	}
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
