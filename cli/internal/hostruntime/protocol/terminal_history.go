package protocol

// TerminalHistoryChunk is output [Start, End) as a zstd frame, both channels in order: a size change is the in-band
// ESC [ 8 ; rows ; columns t. Columns, Rows and Modes are what applied where it starts.
type TerminalHistoryChunk struct {
	Start   uint64 `json:"start"`
	End     uint64 `json:"end"`
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
	Modes   string `json:"modes,omitempty"`
	Data    []byte `json:"data"`
}

// TerminalHistoryPage answers one terminal.v1 "history" request ({before_sequence, max_bytes}, the owner only). Chunks are oldest first and end where the page asked; NextBefore asks
// for the page before them and is 0 when there is nothing older. The first page (no before_sequence) also names the
// boundary it was taken at and Screen, a zstd frame of the visible screen there without any scrollback: a window that
// replayed the chunks paints it over its own visible rows, and no line is doubled or lost.
type TerminalHistoryPage struct {
	Boundary   uint64                 `json:"boundary,omitempty"`
	Screen     []byte                 `json:"screen,omitempty"`
	Chunks     []TerminalHistoryChunk `json:"chunks"`
	NextBefore uint64                 `json:"next_before"`
}
