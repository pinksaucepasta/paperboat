package runtime

import (
	"context"

	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// fileLists answers a granted question for file names: the sealed lists of sends to or from this machine, and the files
// it keeps for a phone.
type fileLists struct {
	held   func(context.Context, operationrevocation.HeldDelivery) ([]storedfiles.File, error)
	sealed func(context.Context, []terminaldetails.SealedList) ([]terminaldetails.FileList, error) // nil: this machine opens none
}

// open leaves out what this machine cannot name.
func (l fileLists) open(ctx context.Context, lists []terminaldetails.SealedList) ([]terminaldetails.FileList, error) {
	named := []terminaldetails.FileList{}
	var sealed []terminaldetails.SealedList
	for _, list := range lists {
		if list.PhoneID == "" {
			sealed = append(sealed, list)
			continue
		}
		files, err := l.held(ctx, operationrevocation.HeldDelivery{AppID: list.PhoneID, DeliveryID: list.RequestID})
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			named = append(named, terminaldetails.FileList{RequestID: list.RequestID, Files: files})
		}
	}
	if l.sealed == nil || len(sealed) == 0 {
		return named, nil
	}
	opened, err := l.sealed(ctx, sealed)
	return append(named, opened...), err
}
