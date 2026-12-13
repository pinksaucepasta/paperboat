//go:build windows

package rootupdate

import (
	"context"
	"fmt"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// HostBusy's dial accepts the work pipe its owner serves and refuses one owned and served by another account.
func TestDialWorkRequiresThePipeOwnersServer(t *testing.T) {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	self := user.User.Sid.String()
	original := workPipe
	t.Cleanup(func() { workPipe = original })
	// Named per owner like statedir.WorkPipe: the owner's dial reaches its own pipe, another SID's dial a different name.
	workPipe = func(owner string) string {
		return fmt.Sprintf(`\\.\pipe\paperboat-rootupdate-test-%d-%s`, windows.GetCurrentProcessId(), owner)
	}
	listener, err := winio.ListenPipe(workPipe(self), &winio.PipeConfig{SecurityDescriptor: "O:" + self + "D:P(A;;GA;;;" + self + ")"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	conn, err := dialWork(context.Background(), self)
	if err != nil {
		t.Fatalf("the owner's own pipe was refused: %v", err)
	}
	_ = conn.Close()
	if conn, err := dialWork(context.Background(), "S-1-5-21-1111111111-2222222222-3333333333-1001"); err == nil {
		_ = conn.Close()
		t.Fatal("a pipe owned and served by another account was accepted")
	}
}
