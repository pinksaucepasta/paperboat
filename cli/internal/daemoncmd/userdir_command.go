package daemoncmd

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/spf13/cobra"
)

// maxMachineProofRequest bounds what paperboatd may hand `__userdir machine-proof` on stdin.
const maxMachineProofRequest = 64 << 10

// userDirCommand is pb daemon __userdir ensure|wipe|machine-proof|home-cleanup (contract B8): the work inside user/ that
// paperboatd needs, run as the login user, because paperboatd as root never opens a path inside user/.
func userDirCommand() *cobra.Command {
	return &cobra.Command{
		Use:           "__userdir ensure|wipe|machine-proof|home-cleanup|authorized-keys",
		Hidden:        true,
		Args:          commandArgs(cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(command *cobra.Command, args []string) error {
			if err := requireLoginUser("__userdir"); err != nil {
				return err
			}
			switch args[0] {
			case "ensure":
				return statedir.UserDirEnsure()
			case "wipe":
				return statedir.UserDirWipe()
			case "home-cleanup":
				return hostinstall.CleanUserHome()
			case "authorized-keys": // sshd's AuthorizedKeysCommand (hostruntimecmd.prepareUserSSHD)
				account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
				if err != nil {
					return err
				}
				keys, err := managedssh.OwnAuthorizedKeys(account.HomeDir, uint32(os.Geteuid()))
				if err != nil {
					return err
				}
				_, err = command.OutOrStdout().Write(keys)
				return err
			case "machine-proof":
				request, err := io.ReadAll(io.LimitReader(command.InOrStdin(), maxMachineProofRequest))
				if err != nil {
					return err
				}
				proof, err := recipeenv.UserSideMachineProof(request)
				if err != nil {
					return err
				}
				_, err = command.OutOrStdout().Write(proof)
				return err
			default:
				return fmt.Errorf("unknown user directory operation %q", args[0])
			}
		},
	}
}
