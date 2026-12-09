package streamauth

import (
	"fmt"
	"io"
	"time"
)

// SSHRefusalPrefix starts the one line a host writes in place of sshd's banner when it refuses an SSH stream,
// so pb's ProxyCommand can say why (F5-09); sshd's banner starts with "SSH-", never with this.
const SSHRefusalPrefix = "PAPERBOAT-REFUSED "

// SSHRefusalWriteBound bounds writing the refusal line: a client that never reads must not hold the host.
const SSHRefusalWriteBound = time.Second

// WriteSSHRefusal writes the refusal line with reason, bounded by SSHRefusalWriteBound. A stream without deadlines
// gets none.
func WriteSSHRefusal(stream io.Writer, reason string) error {
	return WriteSSHRefusalBy(stream, reason, time.Now().Add(SSHRefusalWriteBound))
}

// WriteSSHRefusalBy writes the refusal line with a write deadline fixed by the caller (a caller that waits for the
// write sets it before starting the write, so its wait and the deadline end together).
func WriteSSHRefusalBy(stream io.Writer, reason string, by time.Time) error {
	if deadline, ok := stream.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = deadline.SetWriteDeadline(by)
	}
	_, err := fmt.Fprintf(stream, "%s%s\r\n", SSHRefusalPrefix, reason)
	return err
}
