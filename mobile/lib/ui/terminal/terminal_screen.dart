import 'dart:math' as math;

import 'package:material_ui/material_ui.dart';

import '../../core/core.dart';
import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/settings.dart';
import '../../state/terminal_hub.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/protected_screen.dart';
import '../../widgets/sheets.dart';
import '../../widgets/states.dart';
import '../../widgets/status_dot.dart';
import 'extra_keys.dart';
import 'terminal_composer.dart';
import 'terminal_links_sheet.dart';
import 'terminal_overlay.dart';
import 'terminal_search.dart';
import 'terminal_settings_screen.dart';
import 'terminal_theme_sheet.dart';
import 'terminal_themes.dart';
import 'terminal_view.dart';

enum _Action {
  newTab,
  search,
  selectAll,
  links,
  larger,
  smaller,
  theme,
  settings,
  detach,
  end,
}

/// A machine's terminals: tabs, the native terminal, a state overlay and the extra-keys row.
/// Sessions stay open in [TerminalHub] when this screen closes.
class TerminalScreen extends StatefulWidget {
  const TerminalScreen({
    super.key,
    required this.machineId,
    this.sessionId,
    this.name = '',
    this.named = false,
    this.newSession = false,
  });

  /// The machine whose terminals are on screen, or null: a tapped bell notification then only selects the tab.
  static final showing = ValueNotifier<String?>(null);

  final String machineId;
  final String? sessionId;

  /// The name of [sessionId], when the caller knows it.
  final String name;

  /// A person chose [name].
  final bool named;
  final bool newSession;

  @override
  State<TerminalScreen> createState() => _TerminalScreenState();
}

class _TerminalScreenState extends State<TerminalScreen> {
  TerminalSurfaceController? _controller;
  // The row's Ctrl/Alt latch is the native view's; this shows it and remembers which one is locked.
  bool _ctrl = false;
  bool _alt = false;
  bool _ctrlLock = false;
  bool _altLock = false;
  String? _latchHandle;
  bool _typed = false;
  String? _searching; // the handle of the terminal being searched
  String? _composing; // the handle of the terminal the composer is open over
  bool _opening = false;
  String? _openError;

  @override
  void initState() {
    super.initState();
    TerminalScreen.showing.value = widget.machineId;
    final hub = AppScope.read(context).terminals;
    _opening =
        widget.newSession ||
        widget.sessionId != null ||
        hub.tabsFor(widget.machineId).isEmpty;
    if (_opening) _openSession();
  }

  @override
  void dispose() {
    if (TerminalScreen.showing.value == widget.machineId) {
      TerminalScreen.showing.value = null;
    }
    super.dispose();
  }

  Future<void> _openSession() async {
    final models = AppScope.read(context);
    final machine = models.machines.byId(widget.machineId);
    String? error;
    try {
      if (machine == null) throw StateError('machine missing');
      // Opening a machine resumes its newest running session, as Termius reconnects; "New terminal" starts one.
      if (widget.newSession) {
        await models.terminals.open(machine);
      } else if (widget.sessionId != null) {
        await models.terminals.open(
          machine,
          sessionId: widget.sessionId,
          name: widget.name,
          named: widget.named,
        );
      } else {
        final running = await models.terminals.resumable(machine.id);
        await models.terminals.open(
          machine,
          sessionId: running?.id,
          name: running?.name ?? '',
          named: running?.named ?? false,
        );
      }
    } catch (e) {
      error = errorText(e);
    }
    if (mounted) {
      setState(() {
        _opening = false;
        _openError = error;
      });
    }
  }

  void _retry() {
    setState(() {
      _opening = true;
      _openError = null;
    });
    _openSession();
  }

  Future<void> _newTab() async {
    final models = AppScope.of(context);
    final machine = models.machines.byId(widget.machineId);
    if (machine == null) return;
    try {
      await models.terminals.open(machine);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  // The latch from the row (with its locks) or from the native view after a key used it up (a lock outlives that).
  void _showLatch(bool ctrl, bool alt, {bool? ctrlLock, bool? altLock}) =>
      setState(() {
        _ctrl = ctrl;
        _alt = alt;
        _ctrlLock = ctrl && (ctrlLock ?? _ctrlLock);
        _altLock = alt && (altLock ?? _altLock);
      });

  /// The view is up: the keyboard opens with the first terminal, as Termux's does; another tab leaves it as it is.
  void _created(TerminalSurfaceController controller) {
    _controller = controller;
    if (_typed) return;
    _typed = true;
    _viewCall(controller.focus);
  }

  // The native view encodes the row's keys and sends them; a call to a view that is gone is dropped.
  void _viewCall(Future<void>? Function() call) =>
      call()?.catchError((Object _) {});

  Future<void> _reconnect(TerminalTab tab) async {
    try {
      await AppScope.of(context).terminals.reconnect(tab.handle);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  Future<void> _copy() async {
    final models = AppScope.of(context);
    final copied = await _controller?.copy() ?? false;
    if (!mounted || !copied) return;
    models.haptics.light();
    showMessage(context, 'Copied');
  }

  Future<void> _showLinks() async {
    final controller = _controller;
    if (controller == null) return;
    try {
      final links = await controller.links();
      if (!mounted) return;
      await showTerminalLinks(context, links, controller.openLink);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  void _closeSearch() {
    setState(() => _searching = null);
    _viewCall(() => _controller?.search('', 0));
    _viewCall(() => _controller?.focus());
  }

  void _toggleComposer(TerminalTab tab) {
    if (_searching != null) _closeSearch();
    final open = _composing != tab.handle;
    setState(() => _composing = open ? tab.handle : null);
    if (!open) _viewCall(() => _controller?.focus());
  }

  void _closeComposer() {
    setState(() => _composing = null);
    _viewCall(() => _controller?.focus());
  }

  Future<void> _closeTab(TerminalTab tab, {required bool end}) async {
    final hub = AppScope.of(context).terminals;
    final messenger = ScaffoldMessenger.of(context);
    // The last tab: leave first, so the screen is not left empty while the session closes on the machine.
    if (hub.tabsFor(widget.machineId).length == 1) Navigator.of(context).pop();
    try {
      await (end ? hub.end(tab.handle) : hub.close(tab.handle));
    } catch (e) {
      showMessageOn(messenger, errorText(e));
    }
  }

  Future<void> _detach(TerminalTab tab, String machine) async {
    showMessage(context, '${tab.label} keeps running on $machine');
    await _closeTab(tab, end: false);
  }

  Future<void> _confirmEnd(TerminalTab tab, String machine) async {
    final sure = await confirm(
      context,
      title: 'Close ${tab.label}?',
      body:
          'The shell on $machine ends for everyone, along with anything running in it.',
      action: 'Close terminal',
    );
    if (sure && mounted) await _closeTab(tab, end: true);
  }

  void _menu(_Action action, TerminalTab tab, Settings settings) {
    final machine =
        AppScope.of(context).machines.byId(widget.machineId)?.alias ??
        'the machine';
    switch (action) {
      case _Action.newTab:
        _newTab();
      case _Action.search:
        setState(() {
          _composing = null;
          _searching = tab.handle;
        });
      case _Action.selectAll:
        _controller?.selectAll();
      case _Action.links:
        _showLinks();
      case _Action.theme:
        showTerminalThemes(context, AppScope.read(context));
      case _Action.settings:
        Navigator.of(context).push(
          MaterialPageRoute<void>(
            builder: (_) => const TerminalSettingsScreen(),
          ),
        );
      case _Action.larger:
        settings.setFontSize(
          Settings.steppedFontSize(settings.fontSize, larger: true),
        );
      case _Action.smaller:
        settings.setFontSize(
          Settings.steppedFontSize(settings.fontSize, larger: false),
        );
      case _Action.detach:
        tab.phase == TerminalPhase.ended
            ? _closeTab(tab, end: false)
            : _detach(tab, machine);
      case _Action.end:
        _confirmEnd(tab, machine);
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    // Terminal output can hold secrets: kept out of the recents list, as a password manager does.
    return ProtectedScreen(
      level: ScreenProtection.recents,
      child: ListenableBuilder(
        listenable: Listenable.merge([
          models.terminals,
          models.settings,
          models.session,
          models.machines,
          models.terminalPrefs,
        ]),
        builder: (context, _) {
          final machine = models.machines.byId(widget.machineId);
          final tab = models.terminals.selectedFor(widget.machineId);
          // A phone on its side has little height: the terminal gets all of it that the bars can spare.
          final low = MediaQuery.sizeOf(context).height < 480;
          return Scaffold(
            // The body keeps its size and moves its own parts above the keyboard: see [_body].
            resizeToAvoidBottomInset: false,
            appBar: AppBar(
              toolbarHeight: low ? 48 : null,
              titleSpacing: 0,
              title: _Title(
                machine?.alias ?? '',
                tab?.phase == TerminalPhase.attached && !low ? tab?.path : null,
              ),
              actions: tab == null ? null : _actions(tab, models),
            ),
            body: FocusTraversalGroup(
              child: _body(context, models, tab, low: low),
            ),
          );
        },
      ),
    );
  }

  List<Widget> _actions(TerminalTab tab, AppModels models) => [
    IconButton(
      tooltip: 'Show keyboard',
      onPressed: () => _controller?.focus(),
      icon: const Icon(Icons.keyboard_outlined),
    ),
    IconButton(
      tooltip: 'Copy',
      onPressed: _copy,
      icon: const Icon(Icons.content_copy),
    ),
    IconButton(
      tooltip: 'Paste',
      onPressed: () => _controller?.paste(),
      icon: const Icon(Icons.content_paste),
    ),
    PopupMenuButton<_Action>(
      tooltip: 'More',
      onSelected: (a) => _menu(a, tab, models.settings),
      itemBuilder: (context) => [
        const PopupMenuItem(value: _Action.newTab, child: Text('New terminal')),
        const PopupMenuItem(value: _Action.search, child: Text('Search')),
        const PopupMenuItem(
          value: _Action.selectAll,
          child: Text('Select all'),
        ),
        const PopupMenuItem(
          value: _Action.links,
          child: Text('Links on screen'),
        ),
        const PopupMenuItem(value: _Action.larger, child: Text('Larger text')),
        const PopupMenuItem(
          value: _Action.smaller,
          child: Text('Smaller text'),
        ),
        const PopupMenuItem(value: _Action.theme, child: Text('Theme')),
        const PopupMenuItem(
          value: _Action.settings,
          child: Text('Terminal settings'),
        ),
        const PopupMenuDivider(),
        if (tab.phase == TerminalPhase.ended)
          const PopupMenuItem(value: _Action.detach, child: Text('Close tab'))
        else ...[
          const PopupMenuItem(value: _Action.detach, child: Text('Detach')),
          PopupMenuItem(
            value: _Action.end,
            child: Text(
              'Close terminal',
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ),
        ],
      ],
    ),
  ];

  Widget _body(
    BuildContext context,
    AppModels models,
    TerminalTab? tab, {
    required bool low,
  }) {
    final theme = resolveTerminalTheme(
      models.terminalPrefs.themeId,
      dark: Theme.of(context).brightness == Brightness.dark,
    );
    final machine = models.machines.byId(widget.machineId);
    if (tab == null) {
      if (_openError != null) {
        return LoadError(
          what: 'terminal',
          message: _openError,
          onRetry: _retry,
        );
      }
      // The terminal's own black from the first frame, so it does not turn from the app's colour to black on attach;
      // a screen that is closing (no tab left, not opening) stays blank.
      return ColoredBox(
        color: theme.backgroundColor,
        child: _opening
            ? TerminalOverlay(
                phase: TerminalPhase.connecting,
                online: models.session.online,
                onReconnect: () {},
                onClose: () {},
                background: theme.backgroundColor,
                foreground: theme.foregroundColor,
              )
            : null,
      );
    }
    // Each terminal's native view has its own latch, so a tab switch shows it cleared.
    if (_latchHandle != tab.handle) {
      _latchHandle = tab.handle;
      _ctrl = _alt = _ctrlLock = _altLock = false;
    }
    final tabs = models.terminals.tabsFor(widget.machineId);
    // The native terminal keeps its size and is told what the keyboard covers; the keys row slides up over it.
    final covered = math.max(
      0.0,
      MediaQuery.viewInsetsOf(context).bottom -
          MediaQuery.viewPaddingOf(context).bottom,
    );
    return Column(
      children: [
        if (!low || tabs.length > 1)
          _Tabs(
            tabs: tabs,
            selected: tab,
            onSelect: (h) {
              if (_searching != null) _closeSearch();
              models.terminals.select(widget.machineId, h);
            },
            onNew: _newTab,
          ),
        Expanded(
          child: Container(
            color: theme.backgroundColor,
            child: Stack(
              children: [
                Positioned.fill(
                  child: RepaintBoundary(
                    child: KeyedSubtree(
                      key: ValueKey(tab.handle),
                      child: models.terminalView(
                        context,
                        TerminalViewRequest(
                          handle: tab.handle,
                          fontSize: models.settings.fontSize,
                          theme: theme,
                          label:
                              models.machines.byId(widget.machineId)?.alias ??
                              '',
                          bell: models.terminalPrefs.bell,
                          volumeKeys: models.terminalPrefs.volumeKeys,
                          covered: covered,
                          onCreated: _created,
                          onFontSize: models.settings.setFontSize,
                          onModifiers: (ctrl, alt) {
                            if (mounted) _showLatch(ctrl, alt);
                          },
                        ),
                      ),
                    ),
                  ),
                ),
                Positioned.fill(
                  bottom: covered,
                  child: TerminalOverlay(
                    phase: tab.phase,
                    message: tab.message,
                    online: models.session.online,
                    onReconnect: () => _reconnect(tab),
                    onClose: () => _closeTab(tab, end: false),
                    background: theme.backgroundColor,
                    foreground: theme.foregroundColor,
                  ),
                ),
                if (_searching == tab.handle)
                  Positioned(
                    left: 0,
                    right: 0,
                    bottom: covered,
                    child: TerminalSearchBar(
                      search: (text, step) async =>
                          await _controller?.search(text, step) ??
                          (total: 0, index: -1),
                      onClose: _closeSearch,
                    ),
                  ),
                if (_composing == tab.handle && machine != null)
                  Positioned(
                    left: 0,
                    right: 0,
                    bottom: covered,
                    child: TerminalComposer(
                      key: ValueKey('composer ${tab.sessionId}'),
                      draftKey: '${tab.machineId}/${tab.sessionId}',
                      machine: machine,
                      attached: tab.phase == TerminalPhase.attached,
                      submit: (text, enter) async {
                        final controller = _controller;
                        if (controller == null) {
                          throw StateError('the terminal is not on screen');
                        }
                        await controller.submit(text, enter: enter);
                      },
                      onClose: _closeComposer,
                    ),
                  ),
              ],
            ),
          ),
        ),
        Transform.translate(
          offset: Offset(0, -covered),
          child: SafeArea(
            top: false,
            // Or the row would shrink, and the terminal grow, as the keyboard hides the system's bar.
            maintainBottomViewPadding: true,
            child: ExtraKeys(
              leading: IconButton(
                tooltip: 'Write a prompt',
                isSelected: _composing == tab.handle,
                onPressed: () => _toggleComposer(tab),
                icon: const Icon(Icons.edit_note),
              ),
              keys: models.terminalPrefs.extraKeys,
              scale: models.terminalPrefs.keyScale,
              ctrl: _ctrl,
              alt: _alt,
              ctrlLocked: _ctrlLock,
              altLocked: _altLock,
              onKey: (key) => _viewCall(() => _controller?.sendKey(key)),
              onText: (text) => _viewCall(() => _controller?.sendText(text)),
              onModifiers: (ctrl, alt, ctrlLock, altLock) {
                _showLatch(ctrl, alt, ctrlLock: ctrlLock, altLock: altLock);
                _viewCall(
                  () => _controller?.setModifiers(
                    ctrl: ctrl,
                    alt: alt,
                    ctrlLock: ctrlLock,
                    altLock: altLock,
                  ),
                );
              },
            ),
          ),
        ),
      ],
    );
  }
}

String _phaseWord(TerminalPhase phase) => switch (phase) {
  TerminalPhase.attached => 'Connected',
  TerminalPhase.connecting => 'Connecting',
  TerminalPhase.reconnecting => 'Reconnecting',
  TerminalPhase.closed => 'Closed',
  TerminalPhase.ended => 'Ended',
  TerminalPhase.failed => 'Connection lost',
};

class _Tabs extends StatelessWidget {
  const _Tabs({
    required this.tabs,
    required this.selected,
    required this.onSelect,
    required this.onNew,
  });

  final List<TerminalTab> tabs;
  final TerminalTab selected;
  final void Function(String handle) onSelect;
  final VoidCallback onNew;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Container(
      height: 48,
      decoration: BoxDecoration(
        color: cs.surface,
        border: Border(bottom: BorderSide(color: cs.outlineVariant)),
      ),
      child: Row(
        children: [
          Expanded(
            child: ListView(
              scrollDirection: Axis.horizontal,
              children: [
                for (final tab in tabs)
                  _TabChip(
                    tab: tab,
                    selected: tab.handle == selected.handle,
                    onTap: () => onSelect(tab.handle),
                  ),
              ],
            ),
          ),
          IconButton(
            tooltip: 'New terminal',
            onPressed: onNew,
            icon: const Icon(Icons.add, size: 20),
          ),
        ],
      ),
    );
  }
}

class _TabChip extends StatelessWidget {
  const _TabChip({
    required this.tab,
    required this.selected,
    required this.onTap,
  });

  final TerminalTab tab;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final dot = switch (tab.phase) {
      TerminalPhase.attached => cs.success,
      TerminalPhase.connecting || TerminalPhase.reconnecting => cs.warning,
      TerminalPhase.failed => cs.error,
      _ => cs.outline,
    };
    return Semantics(
      button: true,
      selected: selected,
      label: '${tab.label}, ${_phaseWord(tab.phase)}',
      excludeSemantics: true,
      onTap: onTap,
      child: InkWell(
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minWidth: 48, minHeight: 48),
          padding: const EdgeInsets.symmetric(horizontal: Space.x3),
          decoration: BoxDecoration(
            border: selected
                ? Border(bottom: BorderSide(color: cs.primary, width: 2))
                : null,
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              StatusDot(on: true, color: dot, letters: DotLetters.mixed),
              const SizedBox(width: Space.x2),
              // One width, so that a title that changes moves no tab.
              SizedBox(
                width: 140,
                child: Text(
                  tab.label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: AppText.mono(size: 13, weight: selected ? 600 : 400)
                      .copyWith(
                        color: selected ? cs.onSurface : cs.onSurfaceVariant,
                      ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// The machine name, and under it, quietly, how this terminal is connected: shown only when the core said.
class _Title extends StatelessWidget {
  const _Title(this.name, this.path);

  final String name;
  final ConnectionPath? path;

  @override
  Widget build(BuildContext context) {
    if (path == null) {
      return Text(name, maxLines: 1, overflow: TextOverflow.ellipsis);
    }
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(name, maxLines: 1, overflow: TextOverflow.ellipsis),
        Text(
          '${path!.label} · end-to-end encrypted',
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: text.bodySmall?.copyWith(
            color: Theme.of(context).colorScheme.onSurfaceVariant,
          ),
        ),
      ],
    );
  }
}
