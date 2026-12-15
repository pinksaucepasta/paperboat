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
    widget.models.start();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) widget.models.resumed();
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
        builder: (context, _) => MaterialApp(
          title: 'Paperboat',
          debugShowCheckedModeBanner: false,
          theme: buildTheme(Brightness.light),
          darkTheme: buildTheme(Brightness.dark),
          themeMode: widget.models.settings.themeMode,
          home: const Gate(),
        ),
      ),
    );
  }
}
