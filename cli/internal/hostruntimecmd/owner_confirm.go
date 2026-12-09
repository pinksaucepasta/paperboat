package hostruntimecmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// OwnerConfirmation is an administrator's approval of the account managed SSH on a Windows computer trusts (pb pair,
// pb ssh trust): y/N in the elevated console, or --yes with the exact --account id where nobody can answer.
type OwnerConfirmation struct {
	Command  string // "pb pair", "pb ssh trust": named in the refusals
	Yes      bool
	Account  string
	In       io.Reader
	Terminal bool // In is the elevated console
	Out      io.Writer
}

// ConsoleConfirms reports whether a person can answer: in is a console and out (where the question goes) one too.
func ConsoleConfirms(in io.Reader, out io.Writer) bool {
	file, ok := in.(*os.File)
	return ok && term.IsTerminal(int(file.Fd())) && writerIsTerminal(out)
}

// Confirm returns nil only when the person approved this account (id, email) or --account names exactly id.
func (c OwnerConfirmation) Confirm(id, email string) error {
	if c.Yes {
		if strings.TrimSpace(c.Account) != id {
			return fmt.Errorf("%s --yes needs --account %s (%s, the account managed SSH would trust); nothing was changed", c.Command, id, email)
		}
		return nil
	}
	if !c.Terminal {
		return fmt.Errorf("%s asks an administrator to confirm the account managed SSH trusts; outside a terminal pass --yes --account %s", c.Command, id)
	}
	fmt.Fprintf(c.Out, "Managed SSH will trust %s (account %s) on this machine. Continue? [y/N] ", email, id)
	answer, err := bufio.NewReader(c.In).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		return errors.New("nothing was changed")
	}
	return nil
}
