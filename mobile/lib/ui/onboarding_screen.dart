import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../state/app_models.dart';
import '../theme/motion.dart';
import '../theme/tokens.dart';
import '../widgets/brand_mark.dart';

class _Page {
  const _Page(this.icon, this.title, this.body);
  final IconData icon;
  final String title;
  final String body;
}

const _pages = [
  _Page(
    PhosphorIconsRegular.terminalWindow,
    'Open a terminal on any machine',
    'Your sessions keep running on the machine when you close the app.',
  ),
  _Page(
    PhosphorIconsRegular.paperPlaneTilt,
    'Send and receive files',
    'Send files to a machine. Files it sends arrive in this phone’s Inbox.',
  ),
  _Page(
    PhosphorIconsRegular.shieldCheck,
    'Reach machines by name',
    'Turn on the VPN to open your machines in any app on this phone.',
  ),
];

/// A few calm pages on what Paperboat does on a phone. Skippable.
class OnboardingScreen extends StatefulWidget {
  const OnboardingScreen({super.key});

  @override
  State<OnboardingScreen> createState() => _OnboardingScreenState();
}

class _OnboardingScreenState extends State<OnboardingScreen> {
  final _controller = PageController();
  int _index = 0;

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  void _finish() => AppScope.of(context).settings.markOnboarded();

  void _next() {
    if (_index == _pages.length - 1) {
      _finish();
    } else {
      _controller.nextPage(
        duration: Motion.of(context, Motion.medium2),
        curve: Motion.enter,
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final last = _index == _pages.length - 1;
    return Scaffold(
      body: SafeArea(
        child: FocusTraversalGroup(
          child: Column(
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x6,
                  Space.x3,
                  Space.x2,
                  0,
                ),
                child: Row(
                  children: [
                    const BrandLockup(size: 18),
                    const Spacer(),
                    TextButton(onPressed: _finish, child: const Text('Skip')),
                  ],
                ),
              ),
              Expanded(
                child: PageView(
                  controller: _controller,
                  onPageChanged: (i) => setState(() => _index = i),
                  children: [for (final p in _pages) _PageView(p)],
                ),
              ),
              Row(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  for (var i = 0; i < _pages.length; i++)
                    AnimatedContainer(
                      duration: Motion.of(context, Motion.short4),
                      margin: const EdgeInsets.symmetric(horizontal: 4),
                      width: i == _index ? 20 : 8,
                      height: 8,
                      decoration: BoxDecoration(
                        borderRadius: BorderRadius.circular(4),
                        color: i == _index
                            ? t.foreground
                            : t.mutedForeground.withValues(alpha: 0.35),
                      ),
                    ),
                ],
              ),
              Padding(
                padding: const EdgeInsets.all(Space.x6),
                child: SizedBox(
                  width: double.infinity,
                  child: FilledButton(
                    onPressed: _next,
                    child: Text(last ? 'Get started' : 'Next'),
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

class _PageView extends StatelessWidget {
  const _PageView(this.page);

  final _Page page;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(Space.x6),
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Container(
                width: 72,
                height: 72,
                decoration: BoxDecoration(
                  color: t.surface,
                  borderRadius: BorderRadius.circular(Radii.xl),
                ),
                child: Center(
                  child: PhosphorIcon(page.icon, size: 36, color: t.brandInk),
                ),
              ),
              const SizedBox(height: Space.x6),
              Semantics(
                header: true,
                child: Text(page.title, style: text.headlineSmall),
              ),
              const SizedBox(height: Space.x2),
              Text(
                page.body,
                style: text.bodyLarge?.copyWith(color: t.mutedForeground),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
