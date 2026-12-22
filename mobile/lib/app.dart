import 'package:dynamic_color/dynamic_color.dart';
import 'package:material_ui/material_ui.dart';

import 'state/app_models.dart';
import 'theme/app_theme.dart';
import 'ui/gate.dart';

class PaperboatApp extends StatefulWidget {
  const PaperboatApp({super.key, required this.models});

  final AppModels models;

  @override
  State<PaperboatApp> createState() => _PaperboatAppState();
}

class _PaperboatAppState extends State<PaperboatApp>
    with WidgetsBindingObserver {
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    widget.models.terminalOpener.listen();
    widget.models.start();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.resumed:
        widget.models.resumed();
      case AppLifecycleState.paused:
      case AppLifecycleState.hidden:
        widget.models.backgrounded();
      case AppLifecycleState.inactive:
      case AppLifecycleState.detached:
        break;
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    widget.models.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return AppScope(
      models: widget.models,
      child: ListenableBuilder(
        listenable: widget.models.settings,
        // The dynamic schemes are null before Android 12, off Android, and until the OS answers.
        builder: (context, _) => DynamicColorBuilder(
          builder: (lightDynamic, darkDynamic) {
            final settings = widget.models.settings;
            ColorScheme scheme(Brightness b, ColorScheme? dynamic) =>
                settings.dynamicColor && dynamic != null
                ? dynamic
                : brandScheme(b);
            return MaterialApp(
              navigatorKey: widget.models.navigatorKey,
              navigatorObservers: [widget.models.routes],
              title: 'Paperboat',
              debugShowCheckedModeBanner: false,
              theme: buildTheme(scheme(Brightness.light, lightDynamic)),
              darkTheme: buildTheme(scheme(Brightness.dark, darkDynamic)),
              themeMode: settings.themeMode,
              // On its side, a phone's camera cut-out and navigation bar are left and right of every screen.
              builder: (context, child) => ColoredBox(
                color: Theme.of(context).colorScheme.surface,
                child: SafeArea(top: false, bottom: false, child: child!),
              ),
              home: const Gate(),
            );
          },
        ),
      ),
    );
  }
}
