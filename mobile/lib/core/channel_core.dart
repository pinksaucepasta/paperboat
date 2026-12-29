import 'dart:async';
import 'dart:convert';

import 'package:flutter/services.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'core.dart';
import 'events.dart';
import 'files_models.dart';
import 'models.dart';
import 'usage_models.dart';

/// [Core] over the `paperboat/core` method channel and `paperboat/events` event channel.
class ChannelCore implements Core {
  /// [reportingDsn] and [release] reach the Go core's error reporter (empty DSN: reporting off).
  ChannelCore({this.reportingDsn = '', this.release = ''});

  final String reportingDsn;
  final String release;

  static const _methods = MethodChannel('paperboat/core');
  static const _eventChannel = EventChannel('paperboat/events');

  @override
  late final Stream<CoreEvent> events = _eventChannel
      .receiveBroadcastStream()
      .map(CoreEvent.parse)
      .where((e) => e != null)
      .cast<CoreEvent>();

  Future<Json> _call(String method, [Json args = const {}]) async =>
      await _methods.invokeMapMethod<String, Object?>(method, args) ?? {};

  @override
  Future<CoreState> init(String serverUrl) async => CoreState.fromJson(
    await _call('core.init', {
      'serverUrl': serverUrl,
      'reportingDsn': reportingDsn,
      'release': release,
    }),
  );

  @override
  Future<CoreState> setServer(String url) async =>
      CoreState.fromJson(await _call('server.set', {'url': url}));

  @override
  Future<SignInStart> signInStart({String? deviceName}) async =>
      SignInStart.fromJson(
        await _call('signIn.start', {'deviceName': ?deviceName}),
      );

  @override
  Future<String> renameDevice(String name) async =>
      asText((await _call('device.rename', {'deviceName': name}))['name']) ??
      name;

  @override
  Future<Account> signInWait() async =>
      Account.fromJson(asJson((await _call('signIn.wait'))['account']));

  @override
  Future<void> signInCancel() => _call('signIn.cancel');

  @override
  Future<String?> signOut() async =>
      asText((await _call('signOut'))['message']);

  @override
  Future<List<SavedAccount>> accounts() async => [
    for (final a in asJsonList((await _call('accounts.list'))['items']))
      SavedAccount.fromJson(a),
  ];

  @override
  Future<CoreState> switchAccount(String id) async =>
      CoreState.fromJson(await _call('account.switch', {'id': id}));

  @override
  Future<void> setErrorReports(bool on) => _call('reporting.set', {'on': on});

  @override
  Future<void> reportError({
    required String type,
    String? file,
    String? function,
    int? line,
    String? reference,
  }) => _call('reporting.event', {
    'type': type,
    'file': ?file,
    'function': ?function,
    'line': ?line,
    'reference': ?reference,
  });

  /// What the device keeps so the app opens on it before the network answers: the machine list and the first page of
  /// each list, as the core's own JSON, under `cache.` keys. [forgetCached] counts, so a reply that was on its way
  /// when it ran (a sign-out, a switch) is not kept.
  static const _cachePrefix = 'cache.';
  final _prefs = SharedPreferencesAsync();
  var _forgets = 0;

  /// Calls [method] and keeps the answer under [key] unless it is not a first page of an unsearched list, or [whole]
  /// says part of it is missing.
  Future<Json> _callKept(
    String key,
    String method, [
    Json args = const {},
    bool keep = true,
    bool Function(Json)? whole,
  ]) async {
    final forgotten = _forgets;
    final j = await _call(method, args);
    if (keep && (whole?.call(j) ?? true) && forgotten == _forgets) {
      unawaited(
        _prefs
            .setString('$_cachePrefix$key', jsonEncode(j))
            .catchError((Object _) {}),
      );
    }
    return j;
  }

  /// The kept answer under [key], parsed; an unreadable copy is no copy (the network answer replaces it).
  Future<T?> _readKept<T>(String key, T Function(Json) parse) async {
    final kept = await _prefs.getString('$_cachePrefix$key');
    if (kept == null) return null;
    try {
      return parse(asJson(jsonDecode(kept)));
    } catch (_) {
      return null;
    }
  }

  @override
  Future<UsageSummary> usage({String? period, String? machine}) async {
    final args = <String, Object?>{'period': ?period, 'machine': ?machine};
    return UsageSummary.fromJson(
      await _callKept(
        'usage',
        'usage.get',
        args,
        args.isEmpty, // only the default page is kept
        (j) => UsageSummary.fromJson(j).error == null,
      ),
    );
  }

  @override
  Future<UsageSummary?> keptUsage() =>
      _readKept('usage', UsageSummary.fromJson);

  @override
  Future<void> setForeground(bool foreground) =>
      _call('app.foreground', {'foreground': foreground});

  @override
  Future<MachineList> machines() async =>
      MachineList.fromJson(await _callKept('machines', 'machines.list'));

  @override
  Future<void> setDeviceType(String machineId, String deviceType) => _call(
    'machine.setDeviceType',
    {'machineId': machineId, 'deviceType': deviceType},
  );

  @override
  Future<String> renameMachine(
    String machineId,
    String name, {
    bool phone = false,
  }) async =>
      asText(
        (await _call('machine.rename', {
          'machineId': machineId,
          'name': name,
          if (phone) 'phone': true,
        }))['name'],
      ) ??
      name;

  @override
  Future<void> wakeService(String serviceId) =>
      _call('service.wake', {'serviceId': serviceId});

  @override
  Future<List<PublishedService>> servicesList(String machineId) async {
    final result = asJson(
      await _call('services.list', {'machineId': machineId}),
    );
    return [
      for (final j in asJsonList(result['items'])) PublishedService.fromJson(j),
    ];
  }

  @override
  Future<ExitNodes> exitNodes() async =>
      ExitNodes.fromJson(await _call('exit.list'));

  @override
  Future<VpnState> setExitNode(String machineId) async =>
      VpnState.fromJson(await _call('exit.set', {'machineId': machineId}));

  @override
  Future<MachineList?> cachedMachines() =>
      _readKept('machines', MachineList.fromJson);

  @override
  Future<void> forgetCached() async {
    _forgets++;
    _said.clear();
    for (final key in await _prefs.getKeys()) {
      if (key.startsWith(_cachePrefix)) await _prefs.remove(key);
    }
  }

  @override
  Future<List<TerminalSession>> terminalSessions(String machineId) async => [
    for (final s in asJsonList(
      (await _call('terminal.sessions', {'machineId': machineId}))['sessions'],
    ))
      TerminalSession.fromJson(s),
  ];

  @override
  Future<Paged<TerminalRow>> terminalsList({
    String? machineId,
    bool closed = false,
    String q = '',
    int limit = 50,
    int offset = 0,
  }) async {
    final j = await _callKept(
      _terminalsKey(machineId, closed),
      'terminals.list',
      {
        'machineId': ?machineId,
        'closed': closed,
        'q': q,
        'limit': limit,
        'offset': offset,
      },
      q.isEmpty && offset == 0,
    );
    return _terminals(j);
  }

  static String _terminalsKey(String? machineId, bool closed) =>
      'terminals.${machineId ?? '*'}.$closed';

  /// What each terminal's machine last said, by terminal, for the rows of a refresh.
  final _said = <String, TerminalDetails>{};

  static String _detailsKey(String? machineId) =>
      'terminals.${machineId ?? '*'}.details';

  static Map<String, TerminalDetails> _details(Json j) => {
    for (final MapEntry(:key, :value) in asJson(j['sessions']).entries)
      key: TerminalDetails.fromJson(asJson(value)),
  };

  TerminalRow _withSaid(TerminalRow t) => switch (_said[t.id]) {
    final d? when t.state == 'running' || t.state == 'attached' => t.describe(
      d,
    ),
    _ => t,
  };

  @override
  Future<List<TerminalRow>> describeTerminals(
    List<TerminalRow> rows, {
    String? machineId,
  }) async {
    final open = [
      for (final t in rows)
        if (t.state != 'closed') t.id,
    ];
    if (open.isEmpty) return rows;
    final said = _details(
      await _callKept(_detailsKey(machineId), 'terminals.details', {
        'ids': open,
      }),
    );
    open.forEach(_said.remove);
    _said.addAll(said);
    while (_said.length > 1000) {
      _said.remove(_said.keys.first);
    }
    return [
      for (final t in rows)
        if (said[t.id] case final d?) t.describe(d) else t,
    ];
  }

  Paged<TerminalRow> _terminals(Json j) {
    final next = j['nextOffset'];
    return Paged(
      [
        for (final s in asJsonList(j['sessions']))
          _withSaid(TerminalRow.fromJson(s)),
      ],
      asInt(j['total']),
      next is num ? '${next.toInt()}' : null,
      workspace: asText(j['workspace']),
    );
  }

  @override
  Future<Paged<TerminalRow>?> keptTerminals({
    String? machineId,
    bool closed = false,
  }) async {
    final said = await _readKept(_detailsKey(machineId), _details);
    said?.forEach((id, d) => _said.putIfAbsent(id, () => d));
    return _readKept(_terminalsKey(machineId, closed), _terminals);
  }

  @override
  Future<Paged<TunnelLink>> tunnelsList({
    String? machineId,
    bool ended = false,
    String q = '',
    int limit = 50,
    String? cursor,
  }) async {
    final j = await _callKept(_tunnelsKey(machineId, ended), 'tunnels.list', {
      'machineId': ?machineId,
      'ended': ended,
      'q': q,
      'limit': limit,
      'cursor': ?cursor,
    }, q.isEmpty && cursor == null);
    return _tunnels(j);
  }

  static String _tunnelsKey(String? machineId, bool ended) =>
      'tunnels.${machineId ?? '*'}.${ended ? 'ended' : 'there'}';

  static Paged<TunnelLink> _tunnels(Json j) => Paged(
    [for (final t in asJsonList(j['items'])) TunnelLink.fromJson(t)],
    asInt(j['total']),
    asText(j['nextCursor']),
    workspace: asText(j['workspace']),
  );

  @override
  Future<Paged<TunnelLink>?> keptTunnels({
    String? machineId,
    bool ended = false,
  }) => _readKept(_tunnelsKey(machineId, ended), _tunnels);

  @override
  Future<WorkspaceList> workspaces() async =>
      WorkspaceList.fromJson(await _call('workspaces.list'));

  @override
  Future<Workspace> setWorkspace(String id) async => Workspace.fromJson(
    asJson((await _call('workspace.set', {'id': id}))['current']),
  );

  @override
  Future<String> consoleUrl() async =>
      asText((await _call('console.url'))['url']) ?? '';

  @override
  Future<Set<String>> serverFeatures() async {
    final names = (await _call('server.features'))['features'];
    return {if (names is List) ...names.whereType<String>()};
  }

  @override
  Future<TerminalOpen> terminalOpen(
    String machineId, {
    String? sessionId,
    String? name,
  }) async => TerminalOpen.fromJson(
    await _call('terminal.open', {
      'machineId': machineId,
      'sessionId': ?sessionId,
      'name': ?name,
    }),
  );

  @override
  Future<void> terminalReconnect(String handle) =>
      _call('terminal.reconnect', {'handle': handle});

  @override
  Future<void> terminalClose(String handle) =>
      _call('terminal.close', {'handle': handle});

  @override
  Future<void> terminalEnd(String handle) =>
      _call('terminal.end', {'handle': handle});

  @override
  Future<void> terminalInput(String handle, Uint8List data) =>
      _call('terminal.input', {'handle': handle, 'data': data});

  @override
  Future<List<LocalFile>> filesPick([String source = 'files']) async =>
      _files(await _call('files.pick', {'source': source}));

  @override
  Future<String> filesSend(
    String machineId,
    List<LocalFile> files, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  }) async =>
      asText(
        (await _call('files.send', {
          'machineId': machineId,
          'accessMode': ?accessMode,
          'people': ?people,
          'lifetimeHours': ?lifetimeHours,
          'files': [for (final f in files) f.toJson()],
        }))['transferId'],
      ) ??
      '';

  @override
  Future<List<Phone>> phones() async => [
    for (final p in asJsonList((await _call('phones.list'))['phones']))
      Phone.fromJson(p),
  ];

  @override
  Future<String> filesSendToPhone(
    String phoneId,
    List<LocalFile> files,
  ) async =>
      asText(
        (await _call('files.sendToPhone', {
          'appId': phoneId,
          'files': [for (final f in files) f.toJson()],
        }))['transferId'],
      ) ??
      '';

  @override
  Future<List<String>> filesSendLater(
    List<String> machineIds,
    List<LocalFile> files,
  ) async {
    final answer = await _call('files.sendLater', {
      'machineIds': machineIds,
      'files': [for (final f in files) f.toJson()],
    });
    final ids = answer['transferIds'];
    return [for (final id in ids is List ? ids : const []) ?asText(id)];
  }

  @override
  Future<List<Keeper>> filesKeepers(
    List<String> machineIds, {
    String carrierId = '',
  }) async => [
    for (final k in asJsonList(
      (await _call('files.keepers', {
        'machineIds': machineIds,
        if (carrierId.isNotEmpty) 'carrierId': carrierId,
      }))['keepers'],
    ))
      Keeper.fromJson(k),
  ];

  @override
  Future<void> filesCancel(String transferId) =>
      _call('files.cancel', {'transferId': transferId});

  @override
  Future<void> filesRetry(
    String transferId, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  }) => _call('files.retry', {
    'transferId': transferId,
    'accessMode': ?accessMode,
    'people': ?people,
    'lifetimeHours': ?lifetimeHours,
  });

  @override
  Future<InboxList> inboxList() async =>
      InboxList.fromJson(await _call('inbox.list'));

  @override
  Future<void> inboxOpen(String id) => _call('inbox.open', {'id': id});

  @override
  Future<void> inboxShare(List<String> ids) =>
      _call('inbox.share', {'ids': ids});

  @override
  Future<List<InboxFile>> inboxFolder(String id) async => [
    for (final f in asJsonList(
      (await _call('inbox.folder', {'id': id}))['files'],
    ))
      InboxFile.fromJson(f),
  ];

  @override
  Future<List<LocalFile>> inboxLocalFiles(List<String> ids) async => [
    for (final f in asJsonList(
      (await _call('inbox.localFiles', {'ids': ids}))['files'],
    ))
      LocalFile.fromJson(f),
  ];

  @override
  Future<void> shareLink(String text) => _call('link.share', {'text': text});

  @override
  Future<void> inboxDelete(String id) => _call('inbox.delete', {'id': id});

  @override
  Future<void> inboxSaveAgain() => _call('inbox.saveAgain');

  @override
  Future<RemoteInbox> machineInbox(String machineId, {String q = ''}) async =>
      RemoteInbox.fromJson(
        await _call('machines.inbox', {'machineId': machineId, 'q': q}),
      );

  @override
  Future<String> machineInboxDownload(
    String machineId,
    String fileId,
    String name, {
    bool folder = false,
  }) async =>
      asText(
        (await _call('machines.inboxDownload', {
          'machineId': machineId,
          'fileId': fileId,
          'name': name,
          if (folder) 'folder': true,
        }))['transferId'],
      ) ??
      '';

  @override
  Future<RemoteInbox> machineInboxFolder(
    String machineId,
    String fileId,
  ) async => RemoteInbox.fromJson(
    await _call('machines.inboxFolder', {
      'machineId': machineId,
      'fileId': fileId,
    }),
  );

  @override
  Future<DeleteResult> machineInboxDelete(
    String machineId,
    List<String> fileIds,
  ) async => DeleteResult.fromJson(
    await _call('machines.inboxDelete', {
      'machineId': machineId,
      'fileIds': fileIds,
    }),
  );

  @override
  Future<InboxSends> machineInboxSend(
    String machineId,
    List<String> fileIds,
    String destinationId, {
    String sendId = '',
    String holderId = '',
    bool phone = false,
  }) async => InboxSends.fromJson(
    await _call('machines.inboxSend', {
      'machineId': machineId,
      'fileIds': fileIds,
      'destinationId': destinationId,
      if (sendId.isNotEmpty) 'sendId': sendId,
      if (holderId.isNotEmpty) 'holderId': holderId,
      if (phone) 'phone': true,
    }),
  );

  @override
  Future<ShareRules> shareRules() async =>
      ShareRules.fromJson(await _call('files.shareRules'));

  @override
  Future<ShareLink> machineInboxShare(
    String machineId,
    List<String> fileIds, {
    required int bytes,
    required String accessMode,
    String? people,
    required int lifetimeHours,
  }) async => ShareLink.fromJson(
    await _call('machines.inboxShare', {
      'machineId': machineId,
      'fileIds': fileIds,
      'bytes': bytes,
      'accessMode': accessMode,
      'people': ?people,
      'lifetimeHours': lifetimeHours,
    }),
  );

  @override
  Future<List<FileRequest>> teamRequests() async => [
    for (final r in asJsonList((await _call('teamInbox.requests'))['requests']))
      FileRequest.fromJson(r),
  ];

  @override
  Future<void> teamDecide(String requestId, bool approve, int generation) =>
      _call('teamInbox.decide', {
        'requestId': requestId,
        'decision': approve ? 'approve' : 'decline',
        'expectedGeneration': generation,
      });

  @override
  Future<List<ConfigTeamSyncRequest>> configTeamRequests() async => [
    for (final r in asJsonList(
      (await _call('configSync.teamRequests'))['items'],
    ))
      ConfigTeamSyncRequest.fromJson(r),
  ];

  @override
  Future<void> answerConfigTeamRequest(
    String machineId,
    String repositoryId, {
    required bool accept,
  }) => _call('configSync.answerTeamRequest', {
    'machineId': machineId,
    'repositoryId': repositoryId,
    'accept': accept,
  });

  @override
  Future<({bool syncing, int version})> configSyncStatus(
    String machineId,
  ) async {
    final j = await _call('configSync.status', {'machineId': machineId});
    return (syncing: j['syncing'] == true, version: asInt(j['version']));
  }

  @override
  Future<void> stopConfigSync(String machineId, int expectedVersion) => _call(
    'configSync.stop',
    {'machineId': machineId, 'expectedVersion': expectedVersion},
  );

  @override
  Future<void> teamCancel(String requestId, {String? phoneId}) =>
      _call('teamInbox.cancel', {'requestId': requestId, 'phoneId': ?phoneId});

  @override
  Future<List<ServerTransfer>> teamTransfers() async => [
    for (final t in asJsonList(
      (await _call('teamInbox.transfers'))['transfers'],
    ))
      ServerTransfer.fromJson(t),
  ];

  @override
  Future<Map<String, FileNames>> teamFiles(List<String> ids) async => {
    for (final MapEntry(:key, :value) in asJson(
      (await _call('teamInbox.files', {'ids': ids}))['files'],
    ).entries)
      key: [
        for (final f in asJsonList(value))
          (name: asText(f['name']) ?? '', size: asInt(f['size'], -1)),
      ],
  };

  @override
  Future<TransferMode> transferMode() async =>
      _mode(await _call('files.transferMode'));

  @override
  Future<TransferMode> setTransferMode(TransferMode mode) async =>
      _mode(await _call('files.setTransferMode', {'mode': mode.name}));

  @override
  Future<String> terminalTheme() async =>
      asText((await _call('terminal.theme'))['id']) ?? 'automatic';

  @override
  Future<void> setTerminalTheme(String id) =>
      _call('terminal.setTheme', {'id': id});

  TransferMode _mode(Json j) => TransferMode.values.firstWhere(
    (m) => m.name == j['mode'],
    orElse: () => TransferMode.automatic,
  );

  @override
  Future<VpnState> vpnStart() async =>
      VpnState.fromJson(await _call('vpn.start'));

  @override
  Future<VpnState> vpnStop() async =>
      VpnState.fromJson(await _call('vpn.stop'));

  @override
  Future<VpnState> vpnState() async =>
      VpnState.fromJson(await _call('vpn.state'));

  @override
  Future<CaInfo> caInfo() async => CaInfo.fromJson(await _call('ca.info'));

  @override
  Future<String> caSave() async =>
      asText((await _call('ca.save'))['fileName']) ?? '';

  @override
  Future<void> openSecuritySettings() => _call('settings.openSecurity');

  @override
  Future<void> openBrowser(String url) => _call('browser.open', {'url': url});

  @override
  Future<List<LocalFile>> sharePending() async =>
      _files(await _call('share.pending'));

  @override
  Future<AppInfo> appInfo() async => AppInfo.fromJson(await _call('app.info'));

  @override
  Future<AboutInfo> aboutInfo() async =>
      AboutInfo.fromJson(await _call('about.info'));

  @override
  Future<String> sendReport() async =>
      asText((await _call('report.send'))['reference']) ?? '';

  @override
  Future<SystemPermissions> permissions() async =>
      SystemPermissions.fromJson(await _call('permissions.status'));

  @override
  Future<void> openSystemSettings(SystemSettingsPage page) =>
      _call('settings.open', {'page': page.name});

  @override
  Future<String?> saveFolder() async =>
      asText((await _call('files.saveFolder'))['name']);

  @override
  Future<String?> chooseSaveFolder() async =>
      asText((await _call('files.chooseSaveFolder'))['name']);

  @override
  Future<void> resetSaveFolder() => _call('files.resetSaveFolder');

  @override
  Future<void> protectScreen(String key, ScreenProtection level) =>
      _call('screen.protect', {'key': key, 'level': level.name});

  List<LocalFile> _files(Json result) => [
    for (final f in asJsonList(result['files'])) LocalFile.fromJson(f),
  ];
}
