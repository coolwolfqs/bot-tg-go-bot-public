package common

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// AtomicWriteFile is the shared local persistence primitive for bot-owned
// resources. It writes a private temporary file in the target directory and
// replaces the target only after the complete payload has been written.
// Callers still own resource-level locking and validation.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	if path == "" {
		return fmt.Errorf("持久化路径为空")
	}
	// R125：测试二进制禁止写生产数据目录（fail closed）。
	if err := GuardTestWrite(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".resource-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// AppendAudit appends one JSON object per line to a private audit log. Audit
// failures are returned to the owner so a control-plane operation can decide
// whether a missing audit record is acceptable.
func AppendAudit(path string, event any) error {
	if path == "" {
		return fmt.Errorf("审计路径为空")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// R125：审计/JSONL 追加同样受护栏保护（测试进程禁止写生产目录）。
	f, err := GuardedOpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	return err
}
