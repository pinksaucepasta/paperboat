// Package runtime assembles the machine service from its parts and runs them together.
package runtime

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"

// attachmentNotices says when somebody may have joined or left a terminal, so that the observation tells the server at
// once which terminals are in use (never who). It holds what attaches and detaches: the dispatcher and browser output.
type attachmentNotices struct {
	session.Service
	changed func()
}

func (s attachmentNotices) AttachParticipant(id string, p session.Participant, from uint64) (session.AttachResult, error) {
	defer s.changed()
	return s.Service.AttachParticipant(id, p, from)
}

func (s attachmentNotices) AttachParticipantAtGeneration(id string, p session.Participant, from, generation uint64) (session.AttachResult, error) {
	defer s.changed()
	return s.Service.AttachParticipantAtGeneration(id, p, from, generation)
}

func (s attachmentNotices) AttachLiveParticipant(id string, p session.Participant) (session.AttachResult, error) {
	defer s.changed()
	return s.Service.AttachLiveParticipant(id, p)
}

func (s attachmentNotices) AttachLiveParticipantAtGeneration(id string, p session.Participant, generation uint64) (session.AttachResult, error) {
	defer s.changed()
	return s.Service.AttachLiveParticipantAtGeneration(id, p, generation)
}

func (s attachmentNotices) Detach(id, attachment string) error {
	defer s.changed()
	return s.Service.Detach(id, attachment)
}

func (s attachmentNotices) DetachAttachment(id, attachment string, lease uint64) error {
	defer s.changed()
	return s.Service.DetachAttachment(id, attachment, lease)
}

func (s attachmentNotices) DetachParticipantAtGeneration(id, attachment, account, client string, generation, lease uint64) error {
	defer s.changed()
	return s.Service.DetachParticipantAtGeneration(id, attachment, account, client, generation, lease)
}
