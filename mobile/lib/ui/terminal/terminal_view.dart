import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../../core/models.dart';

/// View-local calls on the native terminal (CONTRACT.md "Native terminal view").
abstract class TerminalSurfaceController {
  /// Copies the selection; false when nothing was selected.
  Future<bool> copy();
  Future<void> paste();
  Future<void> selectAll();
  Future<void> focus();
  Future<void> setFontSize(double size);
  Future<void> setDark(bool dark);

  /// Latched Ctrl/Alt for the next key; the view clears it after one key and says so through
  /// [TerminalViewRequest.onModifiers].
  Future<void> setModifiers({required bool ctrl, required bool alt});

  /// A named key of the extra-keys row (esc, tab, up, down, left, right, home, end, pageUp,
  /// pageDown), encoded like the same hardware key: it follows the terminal's cursor-key mode.
  Future<void> sendKey(String key);

  /// Text typed on the extra-keys row; the latch applies to it like to the keyboard's.
  Future<void> sendText(String text);
}

class TerminalViewRequest {
  const TerminalViewRequest({
    required this.handle,
    required this.fontSize,
    required this.dark,
    required this.onCreated,
    required this.onFontSize,
    required this.onModifiers,
  });

  final String handle;
  final double fontSize;
  final bool dark;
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
  late bool _dark = widget.request.dark;

  @override
  void didUpdateWidget(_AndroidTerminal old) {
    super.didUpdateWidget(old);
    final r = widget.request;
    if (r.fontSize != _fontSize) {
      _fontSize = r.fontSize;
      _controller?.setFontSize(_fontSize);
    }
    if (r.dark != _dark) {
      _dark = r.dark;
      _controller?.setDark(_dark);
    }
  }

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
        'dark': r.dark,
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
  Future<void> setDark(bool dark) =>
      _channel.invokeMethod<void>('setDark', {'dark': dark});

  @override
  Future<void> sendKey(String key) =>
      _channel.invokeMethod<void>('sendKey', {'key': key});

  @override
  Future<void> sendText(String text) =>
      _channel.invokeMethod<void>('sendText', {'text': text});

  @override
  Future<void> setModifiers({required bool ctrl, required bool alt}) =>
      _channel.invokeMethod<void>('setModifiers', {'ctrl': ctrl, 'alt': alt});
}
