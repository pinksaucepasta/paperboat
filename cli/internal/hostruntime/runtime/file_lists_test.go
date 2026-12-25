package runtime

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func TestFileListsNameWhatWaitsForAPhoneBesideSealedLists(t *testing.T) {
	lists := fileLists{
		held: func(_ context.Context, d operationrevocation.HeldDelivery) ([]storedfiles.File, error) {
			if d != (operationrevocation.HeldDelivery{AppID: "phone_1", DeliveryID: "delivery_1"}) {
				return nil, nil
			}
			return []storedfiles.File{{Basename: "a.txt", Size: 1}}, nil
		},
		sealed: func(_ context.Context, sealed []terminaldetails.SealedList) ([]terminaldetails.FileList, error) {
			if len(sealed) != 1 || sealed[0].RequestID != "request_1" {
				t.Errorf("sealed lists = %+v", sealed)
			}
			return []terminaldetails.FileList{{RequestID: "request_1"}}, nil
		},
	}
	asked := []terminaldetails.SealedList{{RequestID: "request_1"}, {RequestID: "delivery_1", PhoneID: "phone_1"}, {RequestID: "delivery_1", PhoneID: "phone_2"}}
	named, err := lists.open(t.Context(), asked)
	if err != nil || len(named) != 2 || named[0].RequestID != "delivery_1" || named[0].Files[0].Basename != "a.txt" || named[1].RequestID != "request_1" {
		t.Fatalf("named = %+v, %v", named, err)
	}
	lists.sealed = nil // a machine without stored files still names a phone's
	if named, err = lists.open(t.Context(), asked); err != nil || len(named) != 1 {
		t.Fatalf("named = %+v, %v", named, err)
	}
}
