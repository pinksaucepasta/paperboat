import 'package:flutter/foundation.dart';

/// The types of CONTRACT.md §1. Values arrive from the platform channel as loosely typed maps.
typedef Json = Map<String, Object?>;

Json asJson(Object? value) =>
    value is Map ? Json.from(value) : <String, Object?>{};

List<Json> asJsonList(Object? value) =>
    value is List ? [for (final e in value) asJson(e)] : const <Json>[];

int asInt(Object? value, [int fallback = 0]) =>
    value is num ? value.toInt() : fallback;

String? asText(Object? value) =>
    value is String && value.isNotEmpty ? value : null;

T _named<T extends Enum>(List<T> values, Object? name, T fallback) {
  for (final v in values) {
    if (v.name == name) return v;
  }
  return fallback;
}

@immutable
class Account {
  const Account({required this.id, required this.email, this.displayName = ''});

  factory Account.fromJson(Json j) => Account(
    id: asText(j['id']) ?? '',
    email: asText(j['email']) ?? '',
    displayName: asText(j['displayName']) ?? '',
  );

  final String id;
  final String email;
  final String displayName;
}

@immutable
class Machine {
  const Machine({
    required this.id,
    required this.alias,
    this.online = false,
    this.state = 'online',
    this.platform = '',
    this.address,
    this.localAddress,
    this.dnsName,
    this.lastSeenAt,
    this.canTerminal = false,
    this.canReceiveFiles = false,
    this.shared = false,
  });

  factory Machine.fromJson(Json j) => Machine(
    id: asText(j['id']) ?? '',
    alias: asText(j['alias']) ?? '',
    online: j['online'] == true,
    state: asText(j['state']) ?? 'online',
    platform: asText(j['platform']) ?? '',
    address: asText(j['address']),
    localAddress: asText(j['localAddress']),
    dnsName: asText(j['dnsName']),
    lastSeenAt: DateTime.tryParse(asText(j['lastSeenAt']) ?? ''),
    canTerminal: j['canTerminal'] == true,
    canReceiveFiles: j['canReceiveFiles'] == true,
    shared: j['shared'] == true,
  );

  final String id;
  final String alias;
  final bool online;

  /// "online", "offline", "pending", "disconnected", "revoked"
  final String state;
  final String platform;

  /// 100.127.x.y
  final String? address;

  /// 127.100.x.y
  final String? localAddress;
  final String? dnsName;
  final DateTime? lastSeenAt;
  final bool canTerminal;
  final bool canReceiveFiles;
  final bool shared;
}

@immutable
class MachineList {
  const MachineList(this.machines, {this.localDomain});

  factory MachineList.fromJson(Json j) => MachineList([
    for (final m in asJsonList(j['machines'])) Machine.fromJson(m),
  ], localDomain: asText(j['localDomain']));

  final List<Machine> machines;
  final String? localDomain;
}

@immutable
class TerminalSession {
  const TerminalSession({
    required this.id,
    required this.name,
    this.createdAt,
    this.attached = 0,
  });

  factory TerminalSession.fromJson(Json j) => TerminalSession(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    createdAt: DateTime.tryParse(asText(j['createdAt']) ?? ''),
    attached: asInt(j['attached']),
  );

  final String id;
  final String name;
  final DateTime? createdAt;

  /// How many viewers are attached.
  final int attached;
}

@immutable
class TerminalOpen {
  const TerminalOpen({
    required this.handle,
    required this.sessionId,
    required this.sessionName,
  });

  factory TerminalOpen.fromJson(Json j) => TerminalOpen(
    handle: asText(j['handle']) ?? '',
    sessionId: asText(j['sessionId']) ?? '',
    sessionName: asText(j['sessionName']) ?? '',
  );

  final String handle;
  final String sessionId;
  final String sessionName;
}

@immutable
class LocalFile {
  const LocalFile({required this.uri, required this.name, this.size = -1});

  factory LocalFile.fromJson(Json j) => LocalFile(
    uri: asText(j['uri']) ?? '',
    name: asText(j['name']) ?? '',
    size: asInt(j['size'], -1),
  );

  Json toJson() => {'uri': uri, 'name': name, 'size': size};

  final String uri;
  final String name;

  /// Bytes, or -1 when Android does not say.
  final int size;
}

@immutable
class InboxFile {
  const InboxFile({
    required this.id,
    required this.name,
    this.size = -1,
    this.receivedAt,
    this.fromMachine,
    this.mime,
  });

  factory InboxFile.fromJson(Json j) => InboxFile(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    size: asInt(j['size'], -1),
    receivedAt: DateTime.tryParse(asText(j['receivedAt']) ?? ''),
    fromMachine: asText(j['fromMachine']),
    mime: asText(j['mime']),
  );

  final String id;
  final String name;
  final int size;
  final DateTime? receivedAt;
  final String? fromMachine;
  final String? mime;
}

@immutable
class InboxList {
  const InboxList(this.files, {this.receiving = false});

  factory InboxList.fromJson(Json j) => InboxList([
    for (final f in asJsonList(j['files'])) InboxFile.fromJson(f),
  ], receiving: j['receiving'] == true);

  final List<InboxFile> files;
  final bool receiving;
}

enum VpnPhase { off, starting, on, stopping, error }

@immutable
class VpnState {
  const VpnState(this.phase, {this.message, this.address, this.privateDns});

  factory VpnState.fromJson(Json j) => VpnState(
    _named(VpnPhase.values, j['state'], VpnPhase.off),
    message: asText(j['message']),
    address: asText(j['address']),
    privateDns: asText(j['privateDns']),
  );

  static const off = VpnState(VpnPhase.off);

  final VpnPhase phase;
  final String? message;

  /// The VPN's own address, "100.127.0.1".
  final String? address;

  /// Android's Private DNS hostname while it is set to one: machine names cannot resolve then.
  final String? privateDns;
}

@immutable
class CaInfo {
  const CaInfo({this.domain, required this.fingerprint, this.installed});

  factory CaInfo.fromJson(Json j) => CaInfo(
    domain: asText(j['domain']),
    fingerprint: asText(j['fingerprint']) ?? '',
    installed: j['installed'] is bool ? j['installed'] as bool : null,
  );

  final String? domain;
  final String fingerprint;

  /// Null when Android cannot tell.
  final bool? installed;
}

@immutable
class AppInfo {
  const AppInfo({
    required this.version,
    this.build = 0,
    this.serverUrl = '',
    this.deviceName = '',
  });

  factory AppInfo.fromJson(Json j) => AppInfo(
    version: asText(j['version']) ?? '',
    build: asInt(j['build']),
    serverUrl: asText(j['serverUrl']) ?? '',
    deviceName: asText(j['deviceName']) ?? '',
  );

  final String version;
  final int build;
  final String serverUrl;
  final String deviceName;
}

/// The result of `core.init`.
@immutable
class CoreState {
  const CoreState({
    required this.signedIn,
    this.account,
    required this.vpn,
    this.serverUrl = '',
    this.customServer = false,
  });

  factory CoreState.fromJson(Json j) => CoreState(
    signedIn: j['signedIn'] == true,
    account: j['account'] == null
        ? null
        : Account.fromJson(asJson(j['account'])),
    vpn: VpnState.fromJson(asJson(j['vpn'])),
    serverUrl: asText(j['serverUrl']) ?? '',
    customServer: j['customServer'] == true,
  );

  final bool signedIn;
  final Account? account;
  final VpnState vpn;

  /// The server this device signs in to; [customServer] when the user chose it instead of the build's.
  final String serverUrl;
  final bool customServer;
}

/// The result of `signIn.start`.
@immutable
class SignInStart {
  const SignInStart({
    required this.userCode,
    required this.verificationUri,
    required this.verificationUriComplete,
    this.expiresIn = 0,
  });

  factory SignInStart.fromJson(Json j) => SignInStart(
    userCode: asText(j['userCode']) ?? '',
    verificationUri: asText(j['verificationUri']) ?? '',
    verificationUriComplete: asText(j['verificationUriComplete']) ?? '',
    expiresIn: asInt(j['expiresIn']),
  );

  final String userCode;
  final String verificationUri;
  final String verificationUriComplete;
  final int expiresIn;
}

enum TerminalPhase { connecting, attached, reconnecting, closed, ended, failed }

enum TransferPhase { preparing, sending, waiting, done, failed, cancelled }

/// One file transfer to a machine, updated by `transfer` events.
@immutable
class Transfer {
  const Transfer({
    required this.id,
    required this.machineId,
    required this.name,
    this.sent = 0,
    this.size = -1,
    this.phase = TransferPhase.preparing,
    this.message,
    this.incoming = false,
  });

  factory Transfer.fromJson(Json j) => Transfer(
    id: asText(j['transferId']) ?? '',
    machineId: asText(j['machineId']) ?? '',
    name: asText(j['name']) ?? '',
    sent: asInt(j['sent']),
    size: asInt(j['size'], -1),
    phase: _named(TransferPhase.values, j['state'], TransferPhase.preparing),
    message: asText(j['message']),
    incoming: j['incoming'] == true,
  );

  final String id;
  final String machineId;
  final String name;
  final int sent;
  final int size;
  final TransferPhase phase;
  final String? message;

  /// A file this device is receiving from a machine (shown as the Inbox's "Receiving"), not a send.
  final bool incoming;

  /// 0..1 when the size is known, otherwise null (indeterminate).
  double? get progress =>
      size > 0 ? (sent / size).clamp(0.0, 1.0).toDouble() : null;

  bool get active =>
      phase == TransferPhase.preparing ||
      phase == TransferPhase.sending ||
      phase == TransferPhase.waiting;

  bool get canRetry =>
      phase == TransferPhase.failed || phase == TransferPhase.cancelled;
}

TerminalPhase parseTerminalPhase(Object? name) =>
    _named(TerminalPhase.values, name, TerminalPhase.connecting);
