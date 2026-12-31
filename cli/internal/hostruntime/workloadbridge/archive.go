package workloadbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// ArchiveMetadata contains stopped-session metadata, never executable input or
// terminal payloads. Available is false while an owner still holds its store.
type ArchiveMetadata struct {
	Available  bool               `json:"available"`
	Generation string             `json:"generation"`
	Snapshots  []session.Snapshot `json:"snapshots"`
	Ended      bool               `json:"ended,omitempty"`    // no process of the owner runs: nobody holds its store
	HeldIDs    []string           `json:"held_ids,omitempty"` // when asked for: the sessions a live owner's store says it runs
}

// ArchiveDeletion is the result of deleting a terminal from the history of every session owner that has ended.
type ArchiveDeletion struct {
	Deleted bool     `json:"deleted"`
	Running []string `json:"running"` // the generations whose owner still runs: those are asked themselves
}

type archiveDeletionRequest struct {
	ID string `json:"id"`
}

func (c *Client) DeleteArchived(ctx context.Context, id string) (deletion ArchiveDeletion, err error) {
	request, err := json.Marshal(archiveDeletionRequest{id})
	if err != nil {
		return deletion, err
	}
	body, err := c.Call(ctx, "owner", "archive-delete", request)
	if err != nil {
		return deletion, err
	}
	return deletion, json.Unmarshal(body, &deletion)
}

// archiveRequest leaves held out when it is not asked: an owner of another version refuses fields it does not know, and
// every new terminal waits for this answer.
type archiveRequest struct {
	Generation string `json:"generation"`
	Held       bool   `json:"held,omitempty"`
}

func (c *Client) ReadArchiveMetadata(ctx context.Context, generation string, held bool) (ArchiveMetadata, error) {
	request, err := json.Marshal(archiveRequest{generation, held})
	if err != nil {
		return ArchiveMetadata{}, err
	}
	body, err := c.Call(ctx, "owner", "archive-metadata", request)
	if err != nil {
		return ArchiveMetadata{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var metadata ArchiveMetadata
	var extra any
	if decoder.Decode(&metadata) != nil || decoder.Decode(&extra) != io.EOF || metadata.Generation != generation || metadata.Available && metadata.Snapshots == nil {
		return ArchiveMetadata{}, session.ErrOwnerUnavailable
	}
	return metadata, nil
}
