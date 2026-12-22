// How a terminal on a Windows machine changes its size (tested by mobile/native/test/conpty_resize_test.cpp).
//
// ConPTY keeps a screen without scrollback: rows it pushed off when the screen shrank are gone for it, so when the
// screen grows again it adds blank rows below and repaints its own rows from the top. An emulator that pulls rows out
// of scrollback at that moment has them overwritten by the repaint. So the emulator does as xterm.js does for ConPTY
// (src/common/buffer/Buffer.ts, windowsPty): it adds blank rows and leaves the scrollback alone.
//
// On a phone that would leave the prompt half way up after the keyboard closes. The rows are still there, so the
// viewport shows them: it sits `lift` rows above the bottom, over the blank rows, until output fills those.
#pragma once

#include <algorithm>
#include <cstdint>
#include <vector>

#include <ghostty/vt.h>

struct ConptyView {
  bool on = false;           // the machine runs Windows
  int lift = 0;              // rows the last growth added below the screen's content
  int shown = 0;             // how many rows above the bottom the viewport was put
  bool scrolled = false;     // the person scrolled further up than that
  size_t scrollback = 0;     // at the growth: more of it, or
  std::vector<uint32_t> top; // another first row, means the program started a new screen
};

template <typename T>
T TerminalData(GhosttyTerminal terminal, GhosttyTerminalData data) {
  T value{};
  ghostty_terminal_get(terminal, data, &value);
  return value;
}

inline std::vector<uint32_t> ActiveRow(GhosttyTerminal terminal, int row) {
  std::vector<uint32_t> text(TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_COLS));
  for (size_t x = 0; x < text.size(); x++) {
    GhosttyPoint point{};
    point.tag = GHOSTTY_POINT_TAG_ACTIVE;
    point.value.coordinate.x = static_cast<uint16_t>(x);
    point.value.coordinate.y = static_cast<uint32_t>(row);
    GhosttyGridRef ref{};
    GhosttyCell cell{};
    if (ghostty_terminal_grid_ref(terminal, point, &ref) != GHOSTTY_SUCCESS ||
        ghostty_grid_ref_cell(&ref, &cell) != GHOSTTY_SUCCESS) {
      continue;
    }
    ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CODEPOINT, &text[x]);
    if (text[x] == ' ') text[x] = 0;
  }
  while (!text.empty() && text.back() == 0) text.pop_back();
  return text;
}

// Rows below both the cursor and the last text of the screen.
inline int BlankRows(GhosttyTerminal terminal) {
  const int last = TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_ROWS) - 1;
  const int cursor = TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_CURSOR_Y);
  int row = last;
  while (row > cursor && ActiveRow(terminal, row).empty()) row--;
  return last - row;
}

inline bool OnPrimaryScreen(GhosttyTerminal terminal) {
  return TerminalData<GhosttyTerminalScreen>(terminal, GHOSTTY_TERMINAL_DATA_ACTIVE_SCREEN) ==
         GHOSTTY_TERMINAL_SCREEN_PRIMARY;
}

inline void UseConpty(GhosttyTerminal terminal, ConptyView* view) {
  const bool pull = false;
  ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_RESIZE_PULL_SCROLLBACK, &pull);
  view->on = true;
}

// Puts the viewport over the blank rows of the last growth. Call after output and after a resize.
inline void ShowLifted(GhosttyTerminal terminal, ConptyView* view) {
  if (!view->on || (view->lift == 0 && view->shown == 0) || !OnPrimaryScreen(terminal)) return;
  const auto scrollback = TerminalData<size_t>(terminal, GHOSTTY_TERMINAL_DATA_SCROLLBACK_ROWS);
  if (view->lift > 0 && (scrollback != view->scrollback || ActiveRow(terminal, 0) != view->top)) view->lift = 0;
  int shown = 0;
  if (view->lift > 0) {
    const int lift = std::min(view->lift, BlankRows(terminal));
    // A repaint in progress (ConPTY hides the cursor for it) can stand on the last row for a moment.
    if (TerminalData<bool>(terminal, GHOSTTY_TERMINAL_DATA_CURSOR_VISIBLE)) view->lift = lift;
    shown = static_cast<int>(std::min(static_cast<size_t>(lift), scrollback));
  }
  view->shown = shown;
  if (view->scrolled) return;
  GhosttyTerminalScrollViewport scroll = {.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_BOTTOM, .value = {.delta = 0}};
  ghostty_terminal_scroll_viewport(terminal, scroll);
  if (shown == 0) return;
  scroll = {.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_DELTA, .value = {.delta = -shown}};
  ghostty_terminal_scroll_viewport(terminal, scroll);
}

inline void ResizeTerminal(GhosttyTerminal terminal, ConptyView* view, uint16_t cols, uint16_t rows,
                           uint32_t cell_width, uint32_t cell_height) {
  const int added = rows - TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_ROWS);
  const bool lifts = view->on && OnPrimaryScreen(terminal);
  // Like the pull it stands in for: only a screen that was full to its last row grows downwards from the scrollback.
  if (lifts && added > 0 && (view->lift > 0 || BlankRows(terminal) == 0)) view->lift += added;
  if (lifts && added < 0) view->lift = std::max(0, view->lift + added);
  ghostty_terminal_resize(terminal, cols, rows, cell_width, cell_height);
  if (!lifts) return;
  view->scrollback = TerminalData<size_t>(terminal, GHOSTTY_TERMINAL_DATA_SCROLLBACK_ROWS);
  view->top = ActiveRow(terminal, 0);
  ShowLifted(terminal, view);
}

// The person scrolled: back at the lifted position (or below it) the viewport follows the output again.
inline void NoteScroll(GhosttyTerminal terminal, ConptyView* view) {
  if (!view->on) return;
  const auto bar = TerminalData<GhosttyTerminalScrollbar>(terminal, GHOSTTY_TERMINAL_DATA_SCROLLBAR);
  view->scrolled = bar.total - bar.len - bar.offset > static_cast<uint64_t>(view->shown);
  if (!view->scrolled) ShowLifted(terminal, view);
}
