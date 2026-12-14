package windowsopenssh

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

const (
	qualificationCommandTimeout = 45 * time.Second
	qualificationCleanupTimeout = 20 * time.Second
	qualificationMaximumDetail  = 2048
	qualificationExpectedExit   = 37
)

var (
	ErrQualification                = errors.New("Windows OpenSSH qualification failed")
	ErrQualificationEnrollment      = errors.New("Windows OpenSSH ephemeral key enrollment failed")
	ErrQualificationAuth            = errors.New("Windows OpenSSH public-key authentication failed")
	ErrQualificationExec            = errors.New("Windows OpenSSH noninteractive exec failed")
	ErrQualificationExitStatus      = errors.New("Windows OpenSSH exit-status verification failed")
	ErrQualificationPTY             = errors.New("Windows OpenSSH PTY verification failed")
	ErrQualificationSCP             = errors.New("Windows OpenSSH scp verification failed")
	ErrQualificationSFTP            = errors.New("Windows OpenSSH sftp verification failed")
	ErrQualificationRestore         = errors.New("Windows OpenSSH ephemeral key restoration failed")
	ErrQualificationRestoreConflict = errors.New("Windows OpenSSH authorized-keys restoration conflict")
	ErrQualificationCleanup         = errors.New("Windows OpenSSH qualification cleanup failed")
)

type QualificationStage string

const (
	QualificationStageSetup        QualificationStage = "setup"
	QualificationStageEnrollment   QualificationStage = "enrollment"
	QualificationStageAuth         QualificationStage = "public_key_authentication"
	QualificationStageExec         QualificationStage = "noninteractive_exec"
	QualificationStageExitStatus   QualificationStage = "exit_status"
	QualificationStagePTY          QualificationStage = "pty"
	QualificationStageSCPUpload    QualificationStage = "scp_upload"
	QualificationStageSCPDownload  QualificationStage = "scp_download"
	QualificationStageSFTPUpload   QualificationStage = "sftp_upload"
	QualificationStageSFTPDownload QualificationStage = "sftp_download"
	QualificationStageRestore      QualificationStage = "restore"
	QualificationStageCleanup      QualificationStage = "cleanup"
)

// QualificationError is deliberately small and safe to return to CLI, logs, and
// JSON callers. It never includes command arguments, key material, or an
// unbounded native-process transcript.
type QualificationError struct {
	Stage    QualificationStage `json:"stage"`
	ExitCode int                `json:"exit_code,omitempty"`
	Detail   string             `json:"detail,omitempty"`
	Cause    error              `json:"-"`
}

func (e *QualificationError) Error() string {
	if e == nil {
		return ErrQualification.Error()
	}
	message := fmt.Sprintf("%s: %s", ErrQualification, e.Stage)
	if e.ExitCode >= 0 {
		message += fmt.Sprintf(" (exit code %d)", e.ExitCode)
	}
	if e.Detail != "" {
		message += ": " + e.Detail
	}
	return message
}

func (e *QualificationError) Unwrap() error {
	if e == nil || e.Cause == nil {
		return ErrQualification
	}
	return errors.Join(ErrQualification, e.Cause)
}

// QualificationReport is safe to persist as release evidence. It contains no
// private paths, credentials, host keys, or native command output.
type QualificationReport struct {
	Identity              string `json:"identity"`
	Port                  uint16 `json:"port"`
	Authenticated         bool   `json:"authenticated"`
	Exec                  bool   `json:"exec"`
	ExitStatus            bool   `json:"exit_status"`
	PTY                   bool   `json:"pty"`
	SCPUpload             bool   `json:"scp_upload"`
	SCPDownload           bool   `json:"scp_download"`
	SFTPUpload            bool   `json:"sftp_upload"`
	SFTPDownload          bool   `json:"sftp_download"`
	Restored              bool   `json:"restored"`
	TemporaryStateRemoved bool   `json:"temporary_state_removed"`
}

func qualificationExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ProcessState != nil {
		return exitErr.ExitCode()
	}
	return -1
}

type authorizedKeysEnrollment struct {
	path             string
	original         []byte
	originalExists   bool
	originalMode     fs.FileMode
	originalSecurity qualificationSecurity
	expected         []byte
	restored         bool
	unlock           func()
}

func (e *authorizedKeysEnrollment) Restore() error {
	if e == nil || e.restored {
		return nil
	}
	defer func() {
		if e.unlock != nil {
			e.unlock()
			e.unlock = nil
		}
	}()
	current, exists, _, err := readQualificationFile(e.path)
	if err != nil {
		return errors.Join(ErrQualificationRestore, err)
	}
	if !exists || !bytes.Equal(current, e.expected) {
		return errors.Join(ErrQualificationRestore, ErrQualificationRestoreConflict)
	}
	if e.originalExists {
		mode := e.originalMode.Perm()
		if mode == 0 {
			mode = 0o600
		}
		if err := atomicfile.Write(e.path, e.original, atomicfile.Options{Mode: mode, OwnerUID: -1, OwnerGID: -1}); err != nil {
			return errors.Join(ErrQualificationRestore, err)
		}
		if err := restoreQualificationSecurity(e.path, e.originalSecurity); err != nil {
			return errors.Join(ErrQualificationRestore, err)
		}
	} else {
		if err := validateQualificationFile(e.path, false); err != nil {
			return errors.Join(ErrQualificationRestore, err)
		}
		if err := os.Remove(e.path); err != nil {
			return errors.Join(ErrQualificationRestore, err)
		}
	}
	final, finalExists, _, err := readQualificationFile(e.path)
	if err != nil || finalExists != e.originalExists || e.originalExists && !bytes.Equal(final, e.original) {
		return errors.Join(ErrQualificationRestore, err, ErrQualificationRestoreConflict)
	}
	e.restored = true
	return nil
}

func readQualificationFile(path string) ([]byte, bool, fs.FileMode, error) {
	if err := validateQualificationFile(path, true); err != nil {
		return nil, false, 0, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, 0o600, nil
	}
	if err != nil {
		return nil, false, 0, err
	}
	value, err := os.ReadFile(path)
	return value, true, info.Mode(), err
}
