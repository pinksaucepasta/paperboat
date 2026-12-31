package browserterminal

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

// machineRange collects one Inbox range a machine-mode connection asked for. Ranges are bounded by
// machinechannel.MaxInboxRange, so the page decides how much is in flight.
type machineRange struct {
	next uint64
	data []byte
	want int
	done chan struct{} // closed when the range is whole
}

// newMachineRange accepts the machine's answer to a read of length bytes from offset.
func newMachineRange(answer machinechannel.InboxRange, streamID uint32, offset, length int64) *machineRange {
	if streamID == 0 || answer.Offset != offset || answer.Length < 0 || answer.Length > min(length, machinechannel.MaxInboxRange) || answer.Size < offset || answer.Length != min(length, answer.Size-offset) {
		return nil
	}
	r := &machineRange{next: uint64(offset), data: make([]byte, 0, answer.Length), want: int(answer.Length), done: make(chan struct{})}
	if r.want == 0 {
		close(r.done)
	}
	return r
}

// add takes the range's next frame; a gap, a repeat or a byte too many is refused.
func (r *machineRange) add(frame protocol.TerminalOutputFrame) bool {
	if frame.StartSequence != r.next || len(frame.Data) == 0 || len(r.data)+len(frame.Data) > r.want {
		return false
	}
	r.data = append(r.data, frame.Data...)
	r.next += uint64(len(frame.Data))
	if len(r.data) == r.want {
		close(r.done)
	}
	return true
}

// Only authored codes reach the console; remote prose never does.
func browserMachineFailure(remoteCode string) (string, string) {
	switch remoteCode {
	case machinechannel.ErrorInboxFileNotFound:
		return remoteCode, "That file or folder is no longer in the machine's Inbox."
	case machinechannel.ErrorInboxFileChanged:
		return remoteCode, "It changed on the machine. Download it again."
	case machinechannel.ErrorInboxUnavailable:
		return remoteCode, "The machine could not read its Inbox. Retry."
	case "capability_disabled":
		return "inbox_unavailable", "The machine has turned off receiving files."
	case "not_found_or_forbidden":
		return remoteCode, "You do not have access to this machine's files."
	case "operation_canceled", "deadline_exceeded", "unavailable", "resource_limit":
		return remoteCode, "The machine could not answer. Retry."
	default:
		return "machine_failed", "The request could not be completed."
	}
}
