import 'package:animations/animations.dart';
import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../state/session_model.dart';
import '../theme/motion.dart';
import '../theme/tokens.dart';
import '../widgets/brand_screen.dart';
import 'home_shell.dart';
import 'onboarding_screen.dart';
import 'sign_in_screen.dart';

/// Picks the screen for the session: starting, sign-in or the app.
class Gate extends StatelessWidget {
  const Gate({super.key});

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: Listenable.merge([models.session, models.settings]),
      builder: (context, _) {
        final (String key, Widget screen) = switch (models.session.phase) {
          SessionPhase.starting => ('starting', const _Starting()),
          SessionPhase.failed => ('failed', const _StartFailed()),
          SessionPhase.signedOut when !models.settings.onboarded => (
            'onboarding',
            const OnboardingScreen(),
          ),
          SessionPhase.signedOut => ('sign-in', const SignInScreen()),
          SessionPhase.signedIn => ('home', const HomeShell()),
        };
        return PageTransitionSwitcher(
          duration: Motion.of(context, Motion.medium2),
          transitionBuilder: (child, primary, secondary) =>
              FadeThroughTransition(
                animation: primary,
                secondaryAnimation: secondary,
                fillColor: Colors.transparent,
                child: child,
              ),
          child: KeyedSubtree(key: ValueKey(key), child: screen),
        );
      },
    );
  }
}

class _Starting extends StatelessWidget {
  const _Starting();

  @override
  Widget build(BuildContext context) {
    return BrandScreen(
      child: Semantics(
        label: 'Starting Paperboat',
        child: const LinearProgressIndicator(
          color: Colors.white,
          backgroundColor: Color(0x33FFFFFF),
        ),
      ),
    );
  }
}

class _StartFailed extends StatelessWidget {
  const _StartFailed();

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final text = Theme.of(context).textTheme;
    return BrandScreen(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            'Paperboat could not start',
            style: text.headlineSmall?.copyWith(color: Colors.white),
          ),
          const SizedBox(height: Space.x2),
          Text(
            models.session.notice ?? '',
            style: text.bodyLarge?.copyWith(color: Colors.white),
          ),
          const SizedBox(height: Space.x6),
          FilledButton(
            style: OnBrand.primary,
            onPressed: models.start,
            child: const Text('Try again'),
          ),
        ],
      ),
    );
  }
}
