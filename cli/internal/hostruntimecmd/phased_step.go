package hostruntimecmd

import (
	"io"
	"os"
	"time"
)

// stepPhase is one labeled part of a long wait: it shows until done reports true (nil for the last phase, which lasts
// until the work ends).
type stepPhase struct {
	text string
	done func() bool
}

// runPhasedStep runs work while showing its phases as consecutive pair steps, moving to the next phase as soon as the
// current one's done check passes (checked every poll). Only one step writes at a time.
func runPhasedStep(w io.Writer, phases []stepPhase, poll time.Duration, work func() error) error {
	result := make(chan error, 1)
	go func() { result <- work() }()
	current := 0
	step := newPairStep(w, phases[0].text)
	step.spin()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case err := <-result:
			step.end(err == nil)
			return err
		case <-ticker.C:
			for current < len(phases)-1 && phases[current].done != nil && phases[current].done() {
				step.end(true)
				current++
				step = newPairStep(w, phases[current].text)
				step.spin()
			}
		}
	}
}

// windowsServicePhases labels the elevated machine setup. When OpenSSH is not in its install folder yet, Paperboat
// installs it inside that step (about half of its time on a fresh machine), so it gets its own label: services start,
// then the OpenSSH folder appears, then pairing's record that it installed OpenSSH appears and the rest finishes.
func windowsServicePhases(sshdPath, installRoot, installRecord string) []stepPhase {
	if fileExists(sshdPath) || installRoot == "" || installRecord == "" {
		return []stepPhase{{text: "Starting the machine services..."}}
	}
	return []stepPhase{
		{text: "Starting the machine services...", done: func() bool { return fileExists(installRoot) }},
		{text: "Installing OpenSSH (needed for pb ssh)...", done: func() bool { return fileExists(installRecord) }},
		{text: "Finishing the machine services..."},
	}
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}
