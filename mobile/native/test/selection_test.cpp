// The app's selection (cpp/selection_view.h) on the app's own emulator library: it stays on its text while output
// arrives, the view holds still under it, and it ends when its text is gone. mobile/tool/test-terminal-resize.sh
// builds and runs it.
#include <cstdio>
#include <string>
#include <vector>

#include "selection_view.h"

namespace {

int failures = 0;

void Check(bool ok, const std::string& what) {
  if (ok) return;
  failures++;
  std::printf("FAIL %s\n", what.c_str());
}

void Equal(const std::string& got, const std::string& want, const std::string& what) {
  Check(got == want, what + ": got \"" + got + "\", want \"" + want + "\"");
}

constexpr int kCols = 40;
constexpr int kRows = 10;

struct Term {
  GhosttyTerminal terminal = nullptr;
  SelectionView view;
  ConptyView conpty;

  explicit Term(size_t scrollback = 10'000'000) {
    ghostty_terminal_new(nullptr, &terminal, kCols, kRows);
    ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES, &scrollback);
  }
  ~Term() {
    FreeSelectionView(&view);
    ghostty_terminal_free(terminal);
  }

  void Write(const std::string& data) {
    WriteOutput(terminal, &view, &conpty, reinterpret_cast<const uint8_t*>(data.data()), data.size());
  }
  // "line 0" upwards, the cursor after the last one.
  void Lines(int from, int to) {
    for (int i = from; i < to; i++) Write((i == 0 ? "" : "\r\n") + std::string("line ") + std::to_string(i));
  }
  void Scroll(int rows) {
    GhosttyTerminalScrollViewport scroll{};
    scroll.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_DELTA;
    scroll.value.delta = rows;
    ghostty_terminal_scroll_viewport(terminal, scroll);
    NoteScroll(terminal, &conpty);
    NoteSelectionScroll(terminal, &view, conpty);
  }
  // The text of a row of the screen as the phone shows it.
  std::string Row(int row) {
    std::string line;
    for (int x = 0; x < kCols; x++) {
      GhosttyGridRef ref{};
      GhosttyCell cell{};
      uint32_t code = 0;
      if (ghostty_terminal_grid_ref(terminal, PointAt(GHOSTTY_POINT_TAG_VIEWPORT, x, row), &ref) == GHOSTTY_SUCCESS &&
          ghostty_grid_ref_cell(&ref, &cell) == GHOSTTY_SUCCESS) {
        ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CODEPOINT, &code);
      }
      line += code >= 32 && code < 127 ? static_cast<char>(code) : ' ';
    }
    line.erase(line.find_last_not_of(' ') + 1);
    return line;
  }
  std::string Selected() {
    const auto text = SelectionText(terminal);
    return std::string(text.begin(), text.end());
  }
  std::vector<int> Ends() { return ViewportSelection(terminal, view); }
  bool Select(int col, int row) { return SelectAt(terminal, &view, conpty, col, row); }
  void Extend(int col, int row) { ExtendSelection(terminal, &view, conpty, col, row); }
};

void WordOrCell() {
  Term t;
  t.Write("alpha beta\r\nwide \xe4\xbd\xa0\xe5\xa5\xbd");
  Check(t.Select(7, 0), "a word can be selected");
  Equal(t.Selected(), "beta", "the word under the finger");
  Check(t.Select(5, 0), "a space can be selected");
  Check(t.Ends() == std::vector<int>({5, 0, 5, 0}), "a space selects its one cell");
  Check(t.Select(20, 7), "an empty place can be selected");
  Check(t.Ends() == std::vector<int>({20, 7, 20, 7}), "an empty place selects its one cell");
  Check(t.Select(6, 1), "the second half of a wide character can be selected");
  Check(!t.Selected().empty(), "the second half of a wide character selects it");
}

void StaysOnItsText() {
  Term t;
  t.Lines(0, 30);  // lines 20 to 29 show
  Check(t.Select(6, 3), "select in line 23");
  Equal(t.Selected(), "23", "selected before output");
  t.Lines(30, 80);
  Equal(t.Selected(), "23", "selected after 50 new lines");
  Equal(t.Row(3), "line 23", "the view did not move under the selection");
  Check(t.Ends() == std::vector<int>({5, 3, 6, 3}), "the ends stayed on their rows");
  t.Scroll(5);
  Check(t.Ends() == std::vector<int>({5, -2, 6, -2}), "a scroll moves the ends with the text, also out of view");
  Equal(t.Selected(), "23", "a scroll keeps the selection");
  t.Write("\x1b[2J\x1b[H");
  Equal(t.Selected(), "23", "clearing the screen leaves a selection in the history alone");
}

void BackToTheLiveScreen() {
  Term t;
  t.Lines(0, 30);
  t.Select(0, 0);
  t.Lines(30, 40);
  EndSelection(t.terminal, &t.view, &t.conpty);
  Equal(t.Row(9), "line 39", "a view that followed the output follows it again");

  t.Scroll(-5);
  t.Select(0, 0);
  EndSelection(t.terminal, &t.view, &t.conpty);
  Equal(t.Row(0), "line 25", "a view scrolled into the history stays there");
}

void Drags() {
  Term t;
  t.Lines(0, 30);
  t.Select(1, 4);  // "line" of line 24
  AnchorSelection(t.terminal, &t.view, 0);
  t.Extend(6, 5);
  Equal(t.Selected(), "line 24\nline 25", "a drag on from the long press extends down");
  t.Extend(0, 3);
  Equal(t.Selected(), "line 23\nline", "and up, keeping the whole word");

  t.Select(1, 4);
  AnchorSelection(t.terminal, &t.view, 2);  // the lower handle
  t.Extend(6, 6);
  Equal(t.Selected(), "line 24\nline 25\nline 26", "the lower handle moves the lower end");
  AnchorSelection(t.terminal, &t.view, 1);  // the upper handle
  t.Scroll(-3);                             // as a drag past the top edge does
  t.Extend(0, 0);
  Equal(t.Selected(), "line 17\nline 18\nline 19\nline 20\nline 21\nline 22\nline 23\nline 24\nline 25\nline 26",
        "a drag past the top edge extends into the history");
  t.Lines(30, 50);
  t.Scroll(1);
  t.Extend(5, 0);
  Equal(t.Selected(), "18\nline 19\nline 20\nline 21\nline 22\nline 23\nline 24\nline 25\nline 26",
        "the fixed end stays on its text after output and a scroll");
}

void EndsWithItsText() {
  Term trimmed(100'000);
  trimmed.Lines(0, 30);
  trimmed.Select(1, 4);
  trimmed.Lines(30, 100'000);
  Check(!trimmed.view.active && trimmed.Ends().empty(), "it ends when the history dropped its text");
  Equal(trimmed.Row(9), "line 99999", "and the view is back at the live screen");

  Term wiped;
  wiped.Lines(0, 30);
  wiped.Select(1, 4);
  wiped.Lines(30, 60);
  wiped.Write("\x1b[3J");
  Check(!wiped.view.active, "it ends when the history is cleared");

  Term other;
  other.Lines(0, 30);
  other.Select(1, 4);
  other.Write("\x1b[?1049h");
  Check(!other.view.active, "it ends when a full-screen program takes the screen");

  Term full;
  full.Write("\x1b[?1049h\x1b[Hfirst row\r\nsecond row\r\nthird row");
  full.Select(0, 1);
  full.Write("\x1b[10;1Hstatus 1");
  Equal(full.Selected(), "second", "full screen: output elsewhere keeps it");
  full.Write("\x1b[10;1H\n\n\n");
  Check(!full.view.active, "full screen: it ends when its text scrolled off: " + full.Selected());
}

}  // namespace

int main() {
  WordOrCell();
  StaysOnItsText();
  BackToTheLiveScreen();
  Drags();
  EndsWithItsText();
  if (failures != 0) return 1;
  std::printf("selection: ok\n");
  return 0;
}
