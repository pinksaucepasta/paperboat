package daemoncmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
	"github.com/spf13/cobra"
)

// maxMachineProofRequest bounds what paperboatd may hand `__userdir machine-proof` on stdin.
const maxMachineProofRequest = 64 << 10

// userDirCommand is pb daemon __userdir ensure|wipe|machine-proof|home-cleanup|left-in-place|agent-skill|authorized-keys: the work inside user/ that
// paperboatd needs, run as the login user, because paperboatd as root never opens a path inside user/.
func userDirCommand() *cobra.Command {
	return &cobra.Command{
		Use:           "__userdir ensure|wipe|machine-proof|home-cleanup|left-in-place|agent-skill|authorized-keys",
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
			case "left-in-place": // root's pb uninstall names what home-cleanup leaves
				return json.NewEncoder(command.OutOrStdout()).Encode(ownedpaths.Foreign(userpaths.Folders(), nil))
			case "agent-skill": // pb install names what it added; the daemon writes it at every start
				folders, err := syncAgentSkill(command)
				for _, folder := range folders {
					fmt.Fprintln(command.OutOrStdout(), folder)
				}
				return err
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

// syncAgentSkill keeps pb's skill for AI agents in the login user's home, or out of it when the person turned it off.
func syncAgentSkill(command *cobra.Command) ([]string, error) {
	cfg, err := loadDaemonConfig(command)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	folders, _, err := agentskill.Sync(home, cfg.ClaudeConfigDirs, cfg.AgentSkill != "off")
	return folders, err
}
