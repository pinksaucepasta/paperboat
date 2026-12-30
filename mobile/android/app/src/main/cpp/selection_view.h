// The app's selection on top of Ghostty's (tested by mobile/native/test/selection_test.cpp).
//
// Ghostty keeps an installed selection on its text through scrolling, reflow and into the history. This adds what it
// does not (Termux: textselection/TextSelectionCursorController.java, TerminalView.onScreenUpdated): the ends a drag
// extends from, a viewport that stays put while output arrives, and the end of the selection once its text is gone.
#pragma once

#include <utility>
#include <vector>

#include <ghostty/vt.h>

#include "conpty_resize.h"

struct SelectionView {
  bool active = false;
  bool follow = false;  // the view showed the live screen: it goes back there when the selection ends
  GhosttyTrackedGridRef first = nullptr;   // a drag extends from the span between
  GhosttyTrackedGridRef second = nullptr;  // these two
  GhosttyTrackedGridRef last = nullptr;    // the selection's lower end: without a value, all its text left the history
  GhosttyTrackedGridRef top = nullptr;     // the viewport's first row while output is written
};

inline void FreeSelectionView(SelectionView* view) {
  ghostty_tracked_grid_ref_free(view->first);
  ghostty_tracked_grid_ref_free(view->second);
  ghostty_tracked_grid_ref_free(view->last);
  ghostty_tracked_grid_ref_free(view->top);
}

inline bool ScrolledUp(GhosttyTerminal terminal, const ConptyView& conpty) {
  const auto bar = TerminalData<GhosttyTerminalScrollbar>(terminal, GHOSTTY_TERMINAL_DATA_SCROLLBAR);
  return bar.total - bar.len - bar.offset > static_cast<uint64_t>(conpty.shown);
}

inline GhosttyPoint PointAt(GhosttyPointTag tag, uint32_t x, uint32_t y) {
  GhosttyPoint point{};
  point.tag = tag;
  point.value.coordinate.x = static_cast<uint16_t>(x);
  point.value.coordinate.y = y;
  return point;
}

// Reading order: by row, then by column.
inline bool Before(const GhosttyPointCoordinate& a, const GhosttyPointCoordinate& b) {
  return a.y < b.y || (a.y == b.y && a.x < b.x);
}

inline bool Track(GhosttyTerminal terminal, GhosttyTrackedGridRef* ref, GhosttyPoint point) {
  if (*ref == nullptr) return ghostty_terminal_grid_ref_track(terminal, point, ref) == GHOSTTY_SUCCESS;
  return ghostty_tracked_grid_ref_set(*ref, terminal, point) == GHOSTTY_SUCCESS;
}

// Where a tracked cell is now, counted from the oldest row of the history; false once its row is gone.
inline bool Tracked(GhosttyTrackedGridRef ref, GhosttyPointCoordinate* out) {
  return ref != nullptr && ghostty_tracked_grid_ref_point(ref, GHOSTTY_POINT_TAG_SCREEN, out) == GHOSTTY_SUCCESS;
}

// The installed selection's ends, the upper one first, counted as Tracked counts.
inline bool SelectionEnds(GhosttyTerminal terminal, GhosttyPointCoordinate* upper, GhosttyPointCoordinate* lower) {
  GhosttySelection selection{};
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_SELECTION, &selection) != GHOSTTY_SUCCESS ||
      ghostty_terminal_point_from_grid_ref(terminal, &selection.start, GHOSTTY_POINT_TAG_SCREEN, upper) !=
          GHOSTTY_SUCCESS ||
      ghostty_terminal_point_from_grid_ref(terminal, &selection.end, GHOSTTY_POINT_TAG_SCREEN, lower) !=
          GHOSTTY_SUCCESS) {
    return false;
  }
  if (Before(*lower, *upper)) std::swap(*upper, *lower);
  return true;
}

// The selection as UTF-8 (soft-wrapped lines joined, trailing blanks dropped); empty without one.
inline std::vector<uint8_t> SelectionText(GhosttyTerminal terminal) {
  std::vector<uint8_t> text;
  GhosttySelection selection{};
  GhosttyFormatter formatter = nullptr;
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_SELECTION, &selection) != GHOSTTY_SUCCESS ||
      ghostty_formatter_terminal_new(nullptr, &formatter, terminal) != GHOSTTY_SUCCESS) {
    return text;
  }
  const bool unwrap = true;
  uint8_t* bytes = nullptr;
  size_t len = 0;
  if (ghostty_formatter_set(formatter, GHOSTTY_FORMATTER_OPT_SELECTION, &selection) == GHOSTTY_SUCCESS &&
      ghostty_formatter_set(formatter, GHOSTTY_FORMATTER_OPT_UNWRAP, &unwrap) == GHOSTTY_SUCCESS &&
      ghostty_formatter_format_alloc(formatter, nullptr, &bytes, &len) == GHOSTTY_SUCCESS && bytes != nullptr) {
    text.assign(bytes, bytes + len);
    ghostty_free(nullptr, bytes, len);
  }
  ghostty_formatter_free(formatter);
  return text;
}

inline void ScrollViewport(GhosttyTerminal terminal, GhosttyTerminalScrollViewportTag tag, size_t row = 0) {
  GhosttyTerminalScrollViewport scroll{};
  scroll.tag = tag;
  scroll.value.row = row;
  ghostty_terminal_scroll_viewport(terminal, scroll);
}

inline void EndSelection(GhosttyTerminal terminal, SelectionView* view, ConptyView* conpty) {
  ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SELECTION, nullptr);
  if (!view->active) return;
  view->active = false;
  if (!view->follow) return;
  ScrollViewport(terminal, GHOSTTY_TERMINAL_SCROLL_VIEWPORT_BOTTOM);
  NoteScroll(terminal, conpty);
}

// Takes the installed selection as the app's.
inline bool HoldSelection(GhosttyTerminal terminal, SelectionView* view, const ConptyView& conpty) {
  GhosttyPointCoordinate upper{}, lower{};
  if (!SelectionEnds(terminal, &upper, &lower) ||
      !Track(terminal, &view->last, PointAt(GHOSTTY_POINT_TAG_SCREEN, lower.x, lower.y))) {
    return false;
  }
  if (!view->active) view->follow = !ScrolledUp(terminal, conpty);
  view->active = true;
  return true;
}

// The word at a viewport cell, or that one cell when it is blank.
inline bool SelectAt(GhosttyTerminal terminal, SelectionView* view, const ConptyView& conpty, int col, int row) {
  if (col < 0 || row < 0) return false;
  GhosttyGridRef ref{};
  GhosttyCell cell{};
  GhosttyCellWide wide = GHOSTTY_CELL_WIDE_NARROW;
  uint32_t code = 0;
  auto read = [&](int x) {
    if (ghostty_terminal_grid_ref(terminal, PointAt(GHOSTTY_POINT_TAG_VIEWPORT, x, row), &ref) != GHOSTTY_SUCCESS ||
        ghostty_grid_ref_cell(&ref, &cell) != GHOSTTY_SUCCESS) {
      return false;
    }
    ghostty_cell_get(cell, GHOSTTY_CELL_DATA_WIDE, &wide);
    ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CODEPOINT, &code);
    return true;
  };
  if (!read(col)) return false;
  // The second half of a wide character is that character.
  if (wide == GHOSTTY_CELL_WIDE_SPACER_TAIL && col > 0 && !read(col - 1)) return false;
  GhosttySelection selection{};
  selection.start = ref;
  selection.end = ref;
  if (code != 0 && code != ' ') {
    GhosttyTerminalSelectWordOptions options{};
    options.size = sizeof(options);
    options.ref = ref;
    GhosttySelection word{};
    if (ghostty_terminal_select_word(terminal, &options, &word) == GHOSTTY_SUCCESS) selection = word;
  }
  return ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SELECTION, &selection) == GHOSTTY_SUCCESS &&
         HoldSelection(terminal, view, conpty);
}

inline bool SelectAll(GhosttyTerminal terminal, SelectionView* view, const ConptyView& conpty) {
  GhosttySelection selection{};
  return ghostty_terminal_select_all(terminal, &selection) == GHOSTTY_SUCCESS &&
         ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SELECTION, &selection) == GHOSTTY_SUCCESS &&
         HoldSelection(terminal, view, conpty);
}

// What the next ExtendSelection keeps selected. [grabbed] 0: all that is selected now (a long press that drags on),
// 1: the lower end (the upper handle is dragged), 2: the upper end (the lower handle is dragged).
inline void AnchorSelection(GhosttyTerminal terminal, SelectionView* view, int grabbed) {
  GhosttyPointCoordinate upper{}, lower{};
  if (!view->active || !SelectionEnds(terminal, &upper, &lower)) return;
  const auto from = grabbed == 1 ? lower : upper;
  const auto to = grabbed == 2 ? upper : lower;
  Track(terminal, &view->first, PointAt(GHOSTTY_POINT_TAG_SCREEN, from.x, from.y));
  Track(terminal, &view->second, PointAt(GHOSTTY_POINT_TAG_SCREEN, to.x, to.y));
}

// Selects from the anchored span to a viewport cell.
inline void ExtendSelection(GhosttyTerminal terminal, SelectionView* view, const ConptyView& conpty, int col,
                            int row) {
  GhosttyPointCoordinate upper{}, lower{}, at{};
  GhosttyGridRef ref{};
  if (!view->active || col < 0 || row < 0 || !Tracked(view->first, &upper) || !Tracked(view->second, &lower) ||
      ghostty_terminal_grid_ref(terminal, PointAt(GHOSTTY_POINT_TAG_VIEWPORT, col, row), &ref) != GHOSTTY_SUCCESS ||
      ghostty_terminal_point_from_grid_ref(terminal, &ref, GHOSTTY_POINT_TAG_SCREEN, &at) != GHOSTTY_SUCCESS) {
    return;
  }
  if (Before(at, upper)) upper = at;
  if (Before(lower, at)) lower = at;
  GhosttySelection selection{};
  if (ghostty_terminal_grid_ref(terminal, PointAt(GHOSTTY_POINT_TAG_SCREEN, upper.x, upper.y), &selection.start) !=
          GHOSTTY_SUCCESS ||
      ghostty_terminal_grid_ref(terminal, PointAt(GHOSTTY_POINT_TAG_SCREEN, lower.x, lower.y), &selection.end) !=
          GHOSTTY_SUCCESS) {
    return;
  }
  ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SELECTION, &selection);
  HoldSelection(terminal, view, conpty);
}

// Output into the terminal. Under a selection the viewport does not move, and the selection ends with its text.
inline void WriteOutput(GhosttyTerminal terminal, SelectionView* view, ConptyView* conpty, const uint8_t* data,
                        size_t len) {
  const bool held = view->active && Track(terminal, &view->top, PointAt(GHOSTTY_POINT_TAG_VIEWPORT, 0, 0));
  // A full-screen program has no history: rows that scroll off are gone, and Ghostty leaves a selection end on the
  // first row. There, other text under an end that is on the first row means the selected text left.
  const bool full_screen = view->active && !OnPrimaryScreen(terminal);
  const auto before = full_screen ? SelectionText(terminal) : std::vector<uint8_t>();
  ghostty_terminal_vt_write(terminal, data, len);
  ShowLifted(terminal, conpty);
  if (!view->active) return;
  GhosttyPointCoordinate upper{}, lower{}, top{};
  if (!Tracked(view->last, &lower) || !SelectionEnds(terminal, &upper, &lower) ||
      (full_screen && lower.y == 0 && SelectionText(terminal) != before)) {
    EndSelection(terminal, view, conpty);
  } else if (held) {
    ScrollViewport(terminal, GHOSTTY_TERMINAL_SCROLL_VIEWPORT_ROW, Tracked(view->top, &top) ? top.y : 0);
  }
}

// The person scrolled: where they are now is where they want to be when the selection ends.
inline void NoteSelectionScroll(GhosttyTerminal terminal, SelectionView* view, const ConptyView& conpty) {
  if (view->active) view->follow = !ScrolledUp(terminal, conpty);
}

// {upper column, upper row, lower column, lower row} counted from the viewport's first row, so a row can be outside
// the screen; empty without a selection of the app's.
inline std::vector<int> ViewportSelection(GhosttyTerminal terminal, const SelectionView& view) {
  GhosttyPointCoordinate upper{}, lower{};
  if (!view.active || !SelectionEnds(terminal, &upper, &lower)) return {};
  const auto bar = TerminalData<GhosttyTerminalScrollbar>(terminal, GHOSTTY_TERMINAL_DATA_SCROLLBAR);
  const int offset = static_cast<int>(bar.offset);
  return {upper.x, static_cast<int>(upper.y) - offset, lower.x, static_cast<int>(lower.y) - offset};
}
