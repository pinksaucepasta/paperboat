package hostruntimecmd

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
)

func TestARefusedUpdateKeepsItsCode(t *testing.T) {
	for code, cause := range map[string]error{
		adminapi.CodeUpdateBusy: rootupdate.ErrInProgress,
		adminapi.CodeDiskFull:   fmt.Errorf("staging: %w", syscall.ENOSPC),
	} {
		_, err := updateAnswer(nil, cause)
		var coded *adminapi.Error
		if !errors.As(err, &coded) || coded.Code != code {
			t.Errorf("%v answered %v, want code %s", cause, err, code)
		}
	}
}
