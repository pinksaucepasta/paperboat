// Throwaway: shows the native terminal fed with a demo string (MainActivity feeds "demo").
import 'package:flutter/services.dart';
import 'package:flutter/widgets.dart';

void main() => runApp(const TerminalDemo());

class TerminalDemo extends StatelessWidget {
  const TerminalDemo({super.key});

  @override
  Widget build(BuildContext context) {
    final padding = MediaQueryData.fromView(View.of(context)).padding;
    return Directionality(
      textDirection: TextDirection.ltr,
      child: Padding(
        padding: padding,
        child: const AndroidView(
          viewType: 'paperboat/terminal',
          creationParams: <String, Object>{
            'handle': 'demo',
            'fontSize': 14.0,
            'dark': true,
          },
          creationParamsCodec: StandardMessageCodec(),
        ),
      ),
    );
  }
}
