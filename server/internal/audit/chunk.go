package audit

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Row is one stored event: every column of audit_events, "" for NULL. Recent events are rows of audit_events, older
// ones sit in audit_chunks: up to ChunkEvents events of one workspace in one compressed value (Pack).
type Row struct {
	Head
	ActorType, ActorID, Workspace, MachineName, SourceMachineID, ChangeType, Reason string
	IP, UserAgent, RequestID, CorrelationID, IdempotencyKey, Metadata, ID           string
	Note, Changes                                                                   string
}

// Head is what filters read of an event. A chunk holds it apart, so a search opens the rest only where something matches.
type Head struct {
	Sequence  int64
	CreatedAt time.Time

	EventType, ResourceType, ResourceID, TargetName, MachineID, Outcome, Result string
	ActorUserID, ActorEmail, ActorTokenID, AccountID                            string
	Targets                                                                     string // JSON: []Target
	ActorKind                                                                   string // the ActorType, for a filter to read
}

type column struct {
	name  string
	field func(*Row) *string
}

// headColumns and tailColumns are the columns of audit_events besides cursor_sequence and created_at, in the order a chunk
// holds them. A new column goes last: the chunks written before it end early and read as "".
var (
	headColumns = []column{
		{"actor_user_id", func(r *Row) *string { return &r.ActorUserID }},
		{"actor_email", func(r *Row) *string { return &r.ActorEmail }},
		{"actor_token_id", func(r *Row) *string { return &r.ActorTokenID }},
		{"account_id", func(r *Row) *string { return &r.AccountID }},
		{"activity_machine_id", func(r *Row) *string { return &r.MachineID }},
		{"event_type", func(r *Row) *string { return &r.EventType }},
		{"resource_type", func(r *Row) *string { return &r.ResourceType }},
		{"resource_id", func(r *Row) *string { return &r.ResourceID }},
		{"activity_target_name", func(r *Row) *string { return &r.TargetName }},
		{"outcome", func(r *Row) *string { return &r.Outcome }},
		{"result", func(r *Row) *string { return &r.Result }},
		{"targets", func(r *Row) *string { return &r.Targets }},
		{"actor_type", func(r *Row) *string { return &r.ActorKind }},
	}
	tailColumns = []column{
		{"activity_workspace_id", func(r *Row) *string { return &r.Workspace }},
		{"actor_type", func(r *Row) *string { return &r.ActorType }},
		{"actor_id", func(r *Row) *string { return &r.ActorID }},
		{"activity_machine_name", func(r *Row) *string { return &r.MachineName }},
		{"source_machine_id", func(r *Row) *string { return &r.SourceMachineID }},
		{"change_type", func(r *Row) *string { return &r.ChangeType }},
		{"reason", func(r *Row) *string { return &r.Reason }},
		{"client_ip", func(r *Row) *string { return &r.IP }},
		{"user_agent", func(r *Row) *string { return &r.UserAgent }},
		{"request_id", func(r *Row) *string { return &r.RequestID }},
		{"correlation_id", func(r *Row) *string { return &r.CorrelationID }},
		{"idempotency_key", func(r *Row) *string { return &r.IdempotencyKey }},
		{"metadata", func(r *Row) *string { return &r.Metadata }},
		{"id", func(r *Row) *string { return &r.ID }},
		{"note", func(r *Row) *string { return &r.Note }},
		{"changes", func(r *Row) *string { return &r.Changes }},
	}
)

var allColumns = slices.Concat(headColumns, tailColumns)

// rowColumns selects a Row from audit_events for scanRow.
var rowColumns = func() string {
	list := "cursor_sequence,created_at"
	for _, c := range allColumns {
		list += ",coalesce(" + c.name + "::text,'')"
	}
	return list
}()

// scanRow reads rowColumns, and more columns after them into more.
func scanRow(rows interface{ Scan(...any) error }, more ...any) (Row, error) {
	var r Row
	into := []any{&r.Sequence, &r.CreatedAt}
	for _, c := range allColumns {
		into = append(into, c.field(&r))
	}
	return r, rows.Scan(append(into, more...)...)
}

// Term is what a chunk's terms hold for a value of one kind: a chunk without it holds no such event. Values share a
// term when their hashes meet, so a reader still checks every event. 18 bits keep the index on them small (posting lists
// instead of one entry per id ever used) and send a lookup into about 0.1 % of the other chunks.
func Term(kind, value string) int32 {
	h := fnv.New32a()
	_, _ = io.WriteString(h, kind+":"+strings.ToLower(value))
	sum := h.Sum32()
	return int32((sum ^ sum>>18) & (1<<18 - 1))
}

// Kinds of Term. TermType also names every dotted prefix of the event type, TermActor the actor's account, e-mail and token,
// TermResource every target. TermStaff is the term of what operators did.
const (
	TermActor        = "actor"
	TermMachine      = "machine"
	TermResource     = "resource"
	TermResourceType = "resource_type"
	TermType         = "type"
	TermResult       = "result"
	TermRequest      = "request"
)

var TermStaff = Term(TermActor, "staff")

// About reports whether id is the event's resource or one of its targets.
func (h *Head) About(id string) bool {
	return h.ResourceID == id || slices.ContainsFunc(h.ParseTargets(), func(t Target) bool { return t.ID == id })
}

// ParseTargets reads the stored Targets.
func (h *Head) ParseTargets() (out []Target) {
	if h.Targets != "" {
		_ = json.Unmarshal([]byte(h.Targets), &out)
	}
	return out
}

// Staff reports whether an operator did it.
func (h *Head) Staff() bool { return h.ActorKind == string(ActorAdmin) }

func terms(rows []Row) []int32 {
	seen := map[int32]bool{}
	add := func(kind, value string) {
		if value != "" {
			seen[Term(kind, value)] = true
		}
	}
	for i := range rows {
		r := &rows[i]
		add(TermActor, r.ActorUserID)
		add(TermActor, r.ActorEmail)
		add(TermActor, r.ActorTokenID)
		if r.Staff() {
			seen[TermStaff] = true
		}
		for _, t := range r.ParseTargets() {
			add(TermResource, t.ID)
		}
		add(TermMachine, r.MachineID)
		add(TermResource, r.ResourceID)
		add(TermResourceType, r.ResourceType)
		add(TermResult, r.Result)
		add(TermRequest, requestOf(*r))
		for i, c := range r.EventType + "." {
			if c == '.' {
				add(TermType, r.EventType[:i])
			}
		}
	}
	out := make([]int32, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

var uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// Marks in a chunk's text: a zero byte, which PostgreSQL text never contains, and a number.
const (
	markEnd   = 0 // the cell ends
	markNewID = 1 // the next UUID of the list goes here
	markID    = 2 // markID+n: the n-th UUID of the list goes here again
)

// encodeChunk writes events, in sequence order, as: their number, the number of UUIDs, each UUID once as 16 bytes, and two
// gzipped texts, one of the Head columns and one of the others, each one column after another. Most of an event is
// random ids, which no compression makes smaller than their 16 bytes; out of the text, they do not spoil it either.
// Sequence and time are differences to the event before (microseconds, as PostgreSQL keeps them).
func encodeChunk(rows []Row) ([]byte, error) {
	var text, ids []byte
	known := map[string]uint64{}
	cell := func(value string) {
		for {
			at := uuidText.FindStringIndex(value)
			if at == nil {
				break
			}
			id := value[at[0]:at[1]]
			text = append(append(text, value[:at[0]]...), 0)
			if n, ok := known[id]; ok {
				text = binary.AppendUvarint(text, markID+n)
			} else {
				known[id] = uint64(len(known))
				raw := uuid.MustParse(id)
				ids = append(ids, raw[:]...)
				text = append(text, markNewID)
			}
			value = value[at[1]:]
		}
		text = append(append(text, value...), 0, markEnd)
	}
	var packed bytes.Buffer
	compress := func(columns []column) error {
		for _, c := range columns {
			for i := range rows {
				cell(*c.field(&rows[i]))
			}
		}
		w, err := gzip.NewWriterLevel(&packed, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err = w.Write(text); err != nil {
			return err
		}
		text = text[:0]
		return w.Close()
	}
	var sequence, micros int64
	for i := range rows {
		cell(strconv.FormatInt(rows[i].Sequence-sequence, 10))
		sequence = rows[i].Sequence
	}
	for i := range rows {
		at := rows[i].CreatedAt.UnixMicro()
		cell(strconv.FormatInt(at-micros, 10))
		micros = at
	}
	if err := compress(headColumns); err != nil {
		return nil, err
	}
	if err := compress(tailColumns); err != nil {
		return nil, err
	}
	out := binary.AppendUvarint(nil, uint64(len(rows)))
	out = append(binary.AppendUvarint(out, uint64(len(known))), ids...)
	return append(out, packed.Bytes()...), nil
}

var errChunk = errors.New("audit chunk is damaged")

// decodeChunk returns the events of a chunk that keep selects, or all of them for a nil keep.
func decodeChunk(data []byte, keep func(*Head) bool) ([]Row, error) {
	number := func() int {
		n, size := binary.Uvarint(data)
		if size <= 0 || n > 1<<24 {
			data = nil
			return -1
		}
		data = data[size:]
		return int(n)
	}
	events, known := number(), number()
	if events < 1 || events > ChunkEvents || known < 0 || len(data) < known*16 {
		return nil, errChunk
	}
	ids := make([]string, known)
	for i := range ids {
		ids[i] = uuid.UUID(data[i*16 : i*16+16]).String()
	}
	texts := bytes.NewReader(data[known*16:])
	cells := chunkText{ids: ids}
	rows := make([]Row, events)
	if err := cells.open(texts); err != nil {
		return nil, err
	}
	var sequence, micros int64
	for i := range rows {
		sequence += cells.nextInt()
		rows[i].Sequence = sequence
	}
	for i := range rows {
		micros += cells.nextInt()
		rows[i].CreatedAt = time.UnixMicro(micros)
	}
	if err := cells.read(headColumns, rows); err != nil {
		return nil, err
	}
	if keep != nil && !slices.ContainsFunc(rows, func(r Row) bool { return keep(&r.Head) }) {
		return nil, nil
	}
	if err := cells.open(texts); err != nil {
		return nil, err
	}
	if err := cells.read(tailColumns, rows); err != nil {
		return nil, err
	}
	if keep != nil {
		rows = slices.DeleteFunc(rows, func(r Row) bool { return !keep(&r.Head) })
	}
	return rows, nil
}

// chunkText reads the cells of a chunk's texts, one after another; bad is set once anything did not fit.
type chunkText struct {
	raw   []byte
	text  string // raw again: cells without a UUID are slices of it
	ids   []string
	at    int
	fresh int // UUIDs met so far, over both texts
	bad   bool
}

// open starts the next text of a chunk.
func (c *chunkText) open(texts *bytes.Reader) error {
	r, err := gzip.NewReader(texts)
	if err != nil {
		return errors.Join(errChunk, err)
	}
	r.Multistream(false)
	if c.raw, err = io.ReadAll(r); err != nil {
		return errors.Join(errChunk, err)
	}
	c.text, c.at = string(c.raw), 0
	return nil
}

// read fills columns of rows from the rest of the open text.
func (c *chunkText) read(columns []column, rows []Row) error {
	for _, column := range columns {
		if c.at == len(c.raw) {
			break // a column added after this chunk was written
		}
		for i := range rows {
			*column.field(&rows[i]) = c.next()
		}
	}
	if c.bad || c.at != len(c.raw) {
		return errChunk
	}
	return nil
}

func (c *chunkText) next() string {
	value := ""
	for {
		n := bytes.IndexByte(c.raw[c.at:], 0)
		if n < 0 {
			return c.fail()
		}
		mark, size := binary.Uvarint(c.raw[c.at+n+1:])
		if size <= 0 {
			return c.fail()
		}
		value += c.text[c.at : c.at+n]
		c.at += n + 1 + size
		id := int(mark) - markID
		switch mark {
		case markEnd:
			return value
		case markNewID:
			id = c.fresh
			c.fresh++
		}
		if id < 0 || id >= len(c.ids) {
			return c.fail()
		}
		value += c.ids[id]
	}
}

func (c *chunkText) fail() string {
	c.bad = true
	return ""
}

func (c *chunkText) nextInt() int64 {
	n, err := strconv.ParseInt(c.next(), 10, 64)
	c.bad = c.bad || err != nil
	return n
}
