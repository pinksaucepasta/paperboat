// Throwaway: shows the native terminal fed with a demo string (MainActivity feeds "demo").
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

void main() => runApp(const TerminalDemo());

class TerminalDemo extends StatelessWidget {
  const TerminalDemo({super.key});

  @override
  Widget build(BuildContext context) {
    return const MaterialApp(
      debugShowCheckedModeBanner: false,
      home: Scaffold(
        body: SafeArea(
          child: AndroidView(
            viewType: 'paperboat/terminal',
            creationParams: <String, Object>{
              'handle': 'demo',
              'fontSize': 14.0,
              'dark': true,
            },
            creationParamsCodec: StandardMessageCodec(),
          ),
        ),
      ),
    );
  }
}
