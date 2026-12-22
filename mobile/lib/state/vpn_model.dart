import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import 'errors.dart';

/// Why the VPN could not start.
class VpnFailure {
  const VpnFailure(this.code, this.message);
  final String code;
  final String message;

  /// Android's consent dialog was refused.
  bool get denied => code == 'vpn_denied';
}

class VpnModel extends ChangeNotifier {
  VpnModel(this._core, this._haptics);

  final Core _core;
  final Haptics _haptics;
  VpnState state = VpnState.off;

  void set(VpnState next) {
    final previous = state.phase;
    state = next;
    if (previous == VpnPhase.starting && next.phase == VpnPhase.on) {
      _haptics.light();
    } else if (next.phase == VpnPhase.error && previous != VpnPhase.error) {
      _haptics.medium();
    }
    notifyListeners();
  }

  /// A state the app makes up while it waits for the core: Private DNS is the phone's and the exit node is chosen, so
  /// both stay named.
  VpnState _local(VpnPhase phase, {String? message}) => VpnState(
    phase,
    message: message,
    privateDns: state.privateDns,
    exit: state.exit,
  );

  /// Off or failed starts it; starting or on stops it, so a tap also aborts a stuck start.
  Future<VpnFailure?> toggle() {
    switch (state.phase) {
      case VpnPhase.off:
      case VpnPhase.error:
        return start();
      case VpnPhase.starting:
      case VpnPhase.on:
        return stop();
      case VpnPhase.stopping:
        return Future.value();
    }
  }

  Future<VpnFailure?> start() async {
    set(_local(VpnPhase.starting));
    try {
      set(await _core.vpnStart());
      return null;
    } catch (e) {
      final failure = VpnFailure(errorCode(e), errorText(e));
      set(
        failure.denied
            ? _local(VpnPhase.off)
            : _local(VpnPhase.error, message: failure.message),
      );
      return failure;
    }
  }

  Future<VpnFailure?> stop() async {
    set(_local(VpnPhase.stopping));
    try {
      set(await _core.vpnStop());
      return null;
    } catch (e) {
      final failure = VpnFailure(errorCode(e), errorText(e));
      set(_local(VpnPhase.error, message: failure.message));
      return failure;
    }
  }
}
