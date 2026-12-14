package windowsopenssh

import (
	"errors"
	"os/exec"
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
