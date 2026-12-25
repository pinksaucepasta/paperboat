import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../../core/models.dart';
import '../../state/settings.dart';
import 'terminal_prefs.dart';
import 'terminal_search.dart';
import 'terminal_themes.dart';

/// View-local calls on the native terminal (CONTRACT.md "Native terminal view").
abstract class TerminalSurfaceController {
  /// Copies the selection; false when nothing was selected.
  Future<bool> copy();
  Future<void> paste();
  Future<void> selectAll();
  Future<void> focus();
  Future<void> setFontSize(double size);
  Future<void> setTheme(TerminalTheme theme);

  /// Latched Ctrl/Alt for the next key; the view clears it after one key and says so through
  /// [TerminalViewRequest.onModifiers]. A locked one stays on until it is turned off.
  Future<void> setModifiers({
    required bool ctrl,
    required bool alt,
    bool ctrlLock = false,
    bool altLock = false,
  });

  /// A named key of the extra-keys row (esc, tab, up, down, left, right, home, end, pageUp,
  /// pageDown), encoded like the same hardware key: it follows the terminal's cursor-key mode.
  Future<void> sendKey(String key);

  /// Text typed on the extra-keys row; the latch applies to it like to the keyboard's.
  Future<void> sendText(String text);

  /// Pastes [text] as one paste, then Enter when [enter].
  Future<void> submit(String text, {required bool enter});

  /// Marks a match of [text] on the screen or in its scrollback and scrolls to it: with a step of 0 the newest, 1 the
  /// next older, -1 the next newer. Empty text ends the search.
  Future<TerminalMatches> search(String text, int step);

  /// The web links on the screen and in its scrollback, newest first, each once.
  Future<List<String>> links();

  /// Hands a web link to the system; throws when no app can open it.
  Future<void> openLink(String url);
}

class TerminalViewRequest {
  const TerminalViewRequest({
    required this.handle,
    required this.fontSize,
    required this.theme,
    required this.label,
    required this.bell,
    required this.volumeKeys,
    required this.covered,
    required this.onCreated,
    required this.onFontSize,
    required this.onModifiers,
  });

  final String handle;
  final double fontSize;
  final TerminalTheme theme;

  /// What the bell notification calls this terminal: the machine's name.
  final String label;
  final BellPrefs bell;

  /// The volume keys make the text larger and smaller.
  final bool volumeKeys;

  /// How much of the view's lower part the keyboard covers, in logical pixels.
  final double covered;
  final void Function(TerminalSurfaceController controller) onCreated;

  /// The person pinched to a new text size.
  final void Function(double size) onFontSize;

  /// A key used up the latched Ctrl/Alt: the new latch (both false today).
  final void Function(bool ctrl, bool alt) onModifiers;
}

typedef TerminalViewBuilder = Widget Function(
  BuildContext context,
  TerminalViewRequest request,
);

/// The real terminal: the native view registered as `paperboat/terminal`.
Widget androidTerminalView(BuildContext context, TerminalViewRequest request) =>
    _AndroidTerminal(request);

class _AndroidTerminal extends StatefulWidget {
  const _AndroidTerminal(this.request);

  final TerminalViewRequest request;

  @override
  State<_AndroidTerminal> createState() => _AndroidTerminalState();
}

class _AndroidTerminalState extends State<_AndroidTerminal> {
  _ChannelController? _controller;
  late double _fontSize = widget.request.fontSize;
  late TerminalTheme _theme = widget.request.theme;
  late BellPrefs _bell = widget.request.bell;
  late String _label = widget.request.label;
  late bool _volumeKeys = widget.request.volumeKeys;

  @override
  void didUpdateWidget(_AndroidTerminal old) {
    super.didUpdateWidget(old);
    final r = widget.request;
    if (r.fontSize != _fontSize) {
      _fontSize = r.fontSize;
      _controller?.setFontSize(_fontSize);
    }
    if (r.theme != _theme) {
      _theme = r.theme;
      _controller?.setTheme(_theme);
    }
    if (r.bell != _bell || r.label != _label) {
      final turnedOn = r.bell.notify && !_bell.notify;
      _bell = r.bell;
      _label = r.label;
      _controller?.setBell(_bell, _label);
      if (turnedOn) _controller?.requestNotifications();
    }
    if (r.covered != old.request.covered) {
      _controller?.setCovered(_physical(r.covered));
    }
    if (r.volumeKeys != _volumeKeys) {
      _volumeKeys = r.volumeKeys;
      _controller?.setVolumeKeys(_volumeKeys);
    }
  }

  int _physical(double covered) =>
      (covered * MediaQuery.devicePixelRatioOf(context)).round();

  void _created(int id) {
    final channel = MethodChannel('paperboat/terminal/$id');
    channel.setMethodCallHandler((call) async {
      if (call.method != 'event') return null;
      final args = asJson(call.arguments);
      final size = args['size'];
      if (args['type'] == 'fontSize' && size is num) {
        _fontSize = size.toDouble();
        widget.request.onFontSize(_fontSize);
      } else if (args['type'] == 'modifiers') {
        widget.request.onModifiers(args['ctrl'] == true, args['alt'] == true);
      }
      return null;
    });
    _controller = _ChannelController(channel);
    // It may have moved while the view was being made.
    _controller!.setCovered(_physical(widget.request.covered));
    // Android asks once, and only a person who turned the notification on is asked.
    if (_bell.notify) _controller!.requestNotifications();
    widget.request.onCreated(_controller!);
  }

  @override
  Widget build(BuildContext context) {
    final r = widget.request;
    return AndroidView(
      viewType: 'paperboat/terminal',
      creationParams: {
        'handle': r.handle,
        'fontSize': r.fontSize,
        'minFontSize': Settings.minFontSize,
        'maxFontSize': Settings.maxFontSize,
        'theme': r.theme.toChannel(),
        'bell': r.bell.toChannel(r.label),
        'volumeKeys': r.volumeKeys,
        'covered': _physical(r.covered),
      },
      creationParamsCodec: const StandardMessageCodec(),
      onPlatformViewCreated: _created,
    );
  }
}

class _ChannelController implements TerminalSurfaceController {
  const _ChannelController(this._channel);

  final MethodChannel _channel;

  @override
  Future<bool> copy() async =>
      (await _channel.invokeMapMethod<String, Object?>('copy'))?['copied'] ==
      true;

  @override
  Future<void> paste() => _channel.invokeMethod<void>('paste');

  @override
  Future<void> selectAll() => _channel.invokeMethod<void>('selectAll');

  @override
  Future<void> focus() => _channel.invokeMethod<void>('focus');

  @override
  Future<void> setFontSize(double size) =>
      _channel.invokeMethod<void>('setFontSize', {'size': size});

  @override
  Future<void> setTheme(TerminalTheme theme) =>
      _channel.invokeMethod<void>('setTheme', theme.toChannel());

  @override
  Future<void> sendKey(String key) =>
      _channel.invokeMethod<void>('sendKey', {'key': key});

  @override
  Future<void> sendText(String text) =>
      _channel.invokeMethod<void>('sendText', {'text': text});

  @override
  Future<void> submit(String text, {required bool enter}) =>
      _channel.invokeMethod<void>('submit', {'text': text, 'enter': enter});

  @override
  Future<TerminalMatches> search(String text, int step) async {
    final reply = await _channel.invokeMapMethod<String, Object?>('search', {
      'text': text,
      'step': step,
    });
    return (
      total: reply?['total'] as int? ?? 0,
      index: reply?['index'] as int? ?? -1,
    );
  }

  @override
  Future<List<String>> links() async {
    final reply = await _channel.invokeMapMethod<String, Object?>('links');
    final links = reply?['links'];
    return links is List ? links.whereType<String>().toList() : const [];
  }

  @override
  Future<void> openLink(String url) =>
      _channel.invokeMethod<void>('openLink', {'url': url});

  Future<void> setBell(BellPrefs bell, String label) =>
      _channel.invokeMethod<void>('setBell', bell.toChannel(label));

  Future<void> setCovered(int px) =>
      _channel.invokeMethod<void>('setCovered', {'px': px});

  Future<void> setVolumeKeys(bool on) =>
      _channel.invokeMethod<void>('setVolumeKeys', {'on': on});

  Future<void> requestNotifications() =>
      _channel.invokeMethod<void>('requestNotifications');

  @override
  Future<void> setModifiers({
    required bool ctrl,
    required bool alt,
    bool ctrlLock = false,
    bool altLock = false,
  }) => _channel.invokeMethod<void>('setModifiers', {
    'ctrl': ctrl,
    'alt': alt,
    'ctrlLock': ctrlLock,
    'altLock': altLock,
  });
}
