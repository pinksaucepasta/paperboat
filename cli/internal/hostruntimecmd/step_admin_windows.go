package hostruntimecmd

import "context"

// authorizeAdministratorForStep: Windows asks through the UAC dialog, never on the console, so a step may spin.
func authorizeAdministratorForStep(context.Context) bool { return true }
