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

  /// Latched Ctrl/Alt for the next key typed on Android's keyboard.
  Future<void> setModifiers({required bool ctrl, required bool alt});
}

class TerminalViewRequest {
  const TerminalViewRequest({
    required this.handle,
    required this.fontSize,
    required this.dark,
    required this.onCreated,
    required this.onFontSize,
  });

  final String handle;
  final double fontSize;
  final bool dark;
  final void Function(TerminalSurfaceController controller) onCreated;

  /// The person pinched to a new text size.
  final void Function(double size) onFontSize;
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
      final args = asJson(call.arguments);
      final size = args['size'];
      if ((call.method == 'fontSize' || args['type'] == 'fontSize') &&
          size is num) {
        _fontSize = size.toDouble();
        widget.request.onFontSize(_fontSize);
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
  Future<void> setModifiers({required bool ctrl, required bool alt}) =>
      _channel.invokeMethod<void>('setModifiers', {'ctrl': ctrl, 'alt': alt});
}
