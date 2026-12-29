import 'package:flutter/foundation.dart';

import 'models.dart';

/// Another phone of the account, signed in with the app: files can be sent to it, open or closed.
@immutable
class Phone {
  const Phone({
    required this.id,
    required this.name,
    this.online = false,
    this.lastSeenAt,
    this.tags = const [],
    this.deviceType = 'phone',
  });

  factory Phone.fromJson(Json j) => Phone(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    online: j['online'] == true,
    lastSeenAt: DateTime.tryParse(asText(j['lastSeenAt']) ?? ''),
    tags: asTags(j['tags']),
    deviceType: asText(j['deviceType']) ?? 'phone',
  );

  final String id;
  final String name;
  final List<String> tags;

  /// The icon chosen for it, else 'phone'.
  final String deviceType;

  /// Paperboat is open on it.
  final bool online;
  final DateTime? lastSeenAt;
}

/// What keeps files for a computer that is offline: storage, or the machine [holder]; neither when nothing can.
@immutable
class Keeper {
  const Keeper(
    this.id, {
    this.stored = false,
    this.holder = '',
    this.holderId = '',
    this.notAllowed = false,
  });

  factory Keeper.fromJson(Json j) => Keeper(
    asText(j['id']) ?? '',
    stored: j['stored'] == true,
    holder: asText(j['holder']) ?? '',
    holderId: asText(j['holderId']) ?? '',
    notAllowed: j['notAllowed'] == true,
  );

  /// The computer that is offline.
  final String id;
  final bool stored;
  final String holder;
  final String holderId;

  /// A machine could, but the team's policy does not let it.
  final bool notAllowed;

  bool get keeps => stored || holder.isNotEmpty;
}

/// One file or folder in a machine's Inbox, as `machines.inbox` lists it.
@immutable
class RemoteFile {
  const RemoteFile({
    required this.id,
    required this.name,
    this.size = -1,
    this.receivedAt,
    this.folder = false,
    this.items = 0,
  });

  /// A file or folder received on this phone, listed as one of a machine's Inbox is.
  RemoteFile.received(InboxFile f)
    : this(
        id: f.id,
        name: f.name,
        size: f.size,
        receivedAt: f.receivedAt,
        folder: f.isFolder,
        items: f.items,
      );

  factory RemoteFile.fromJson(Json j) => RemoteFile(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    size: asInt(j['size'], -1),
    receivedAt: DateTime.tryParse(asText(j['receivedAt']) ?? ''),
    folder: j['folder'] == true,
    items: asInt(j['items']),
  );

  final String id;
  final String name;
  final int size;
  final DateTime? receivedAt;
  final bool folder;

  /// What a folder holds itself, counted up to 1,000.
  final int items;
}

/// The newest files of a machine's Inbox; [truncated] when it holds more than [items] shows.
@immutable
class RemoteInbox {
  const RemoteInbox(
    this.items, {
    this.total = 0,
    this.truncated = false,
    this.leftOut = false,
  });

  factory RemoteInbox.fromJson(Json j) => RemoteInbox(
    [for (final f in asJsonList(j['items'])) RemoteFile.fromJson(f)],
    total: asInt(j['total']),
    truncated: j['truncated'] == true,
    leftOut: j['leftOut'] == true,
  );

  static const empty = RemoteInbox([]);

  final List<RemoteFile> items;
  final int total;
  final bool truncated;

  /// A folder's listing that left links out.
  final bool leftOut;
}

/// What `machines.inboxDelete` did: the ids it removed and, per file, why it could not.
@immutable
class DeleteResult {
  const DeleteResult(this.deleted, this.failed);

  factory DeleteResult.fromJson(Json j) => DeleteResult(
    [for (final id in (j['deleted'] as List? ?? const [])) '$id'],
    [
      for (final f in asJsonList(j['failed']))
        (
          id: asText(f['id']) ?? '',
          code: asText(f['code']) ?? '',
          message: asText(f['message']) ?? '',
        ),
    ],
  );

  final List<String> deleted;
  final List<({String id, String code, String message})> failed;
}

/// What several files and folders are called together; one goes by its name.
String namesOf(List<RemoteFile> files) {
  if (files.length == 1) return files.first.name;
  final folders = files.where((f) => f.folder).length;
  return '${files.length} ${folders == 0
      ? 'files'
      : folders == files.length
      ? 'folders'
      : 'files and folders'}';
}

/// The most files and folders one link leads to, and one send takes.
const maxTogether = 100;

/// How far a machine is with sending its Inbox files to another one, from `machines.inboxSend`.
@immutable
class InboxSends {
  const InboxSends(this.sendId, this.sends);

  factory InboxSends.fromJson(Json j) => InboxSends(asText(j['sendId']) ?? '', [
    for (final s in asJsonList(j['sends']))
      (
        id: asText(s['id']) ?? '',
        state: asText(s['state']) ?? 'unknown',
        error: asText(s['error']) ?? '',
      ),
  ]);

  final String sendId;
  final List<({String id, String state, String error})> sends;
}

/// A link to files and folders of an Inbox, from `machines.inboxShare`.
@immutable
class ShareLink {
  const ShareLink({
    this.id = '',
    required this.url,
    this.expiresAt,
    this.access = '',
  });

  factory ShareLink.fromJson(Json j) => ShareLink(
    id: asText(j['id']) ?? '',
    url: asText(j['url']) ?? '',
    expiresAt: DateTime.tryParse(asText(j['expiresAt']) ?? ''),
    access: asText(j['access']) ?? '',
  );

  /// The tunnel it is, for its page in the console.
  final String id;
  final String url;
  final DateTime? expiresAt;

  /// Who can open it, as a tunnel's row has it: `me`, `people`, `anyone`, `team` or `rules`.
  final String access;
}

/// What the choice of who can open a link depends on, from `files.shareRules`.
@immutable
class ShareRules {
  const ShareRules({this.defaultAccess = 'private', this.signIn = false});

  factory ShareRules.fromJson(Json j) => ShareRules(
    defaultAccess: asText(j['defaultAccess']) ?? 'private',
    signIn: j['signInRequired'] == true,
  );

  final String defaultAccess;

  /// The Free plan's public link signs people in first, so "Anyone with the link" is not offered.
  final bool signIn;

  /// The answers of the console's Share dialog (free-browser-gate.tsx offeredAudiences).
  List<String> get offered => [
    'me',
    'people',
    if (!signIn) 'anyone',
    if (defaultAccess == 'team') 'team',
  ];

  /// The one chosen from the start (free-browser-gate.tsx audienceOf).
  String get usual => switch (defaultAccess) {
    'team' => 'team',
    'public' when !signIn => 'anyone',
    _ => 'me',
  };
}

/// The files of a request, as the machine that holds the key to their sealed list names them.
typedef FileNames = List<({String name, int size})>;

/// "photo.jpg", "photo.jpg and 2 more", or "3 files" without the names. A list that is not the [count] files of
/// [total] bytes the sender declared says so.
String filesTitle(FileNames files, int count, int total) {
  final counted = count == 1 ? '1 file' : '$count files';
  if (files.isEmpty) return counted;
  final size = files.fold(0, (sum, f) => sum + f.size);
  if (files.length != count || size != total) {
    return '$counted declared, but the file list differs';
  }
  final more = files.length - 1;
  return more > 0 ? '${files.first.name} and $more more' : files.first.name;
}

/// A file another machine wants to send to one of yours, waiting for approval ("Waiting for you").
@immutable
class FileRequest {
  const FileRequest({
    required this.id,
    this.sourceName = '',
    this.destinationId = '',
    this.destinationName = '',
    this.files = const [],
    this.fileCount = 0,
    this.totalBytes = -1,
    this.stored = false,
    this.expiresAt,
    this.generation = 0,
  });

  factory FileRequest.fromJson(Json j) => FileRequest(
    id: asText(j['requestId']) ?? '',
    sourceName: asText(j['sourceMachineName']) ?? '',
    destinationId: asText(j['destinationMachineId']) ?? '',
    destinationName: asText(j['destinationMachineName']) ?? '',
    fileCount: asInt(j['fileCount']),
    totalBytes: asInt(j['totalBytes'], -1),
    stored: j['stored'] == true,
    expiresAt: DateTime.tryParse(asText(j['expiresAt']) ?? ''),
    generation: asInt(j['decisionGeneration']),
  );

  final String id;
  final String sourceName;
  final String destinationId;
  final String destinationName;

  /// Empty until one of the user's machines opened the sealed list ([withFiles]).
  final FileNames files;
  final int fileCount;
  final int totalBytes;

  /// Sealed on the server: its file names are not readable here, and only the console can approve it.
  final bool stored;
  final DateTime? expiresAt;

  /// Sent back with the decision so a request that changed meanwhile is refused (`conflict`).
  final int generation;

  String get title => filesTitle(files, fileCount, totalBytes);

  FileRequest withFiles(FileNames? files) => FileRequest(
    id: id,
    sourceName: sourceName,
    destinationId: destinationId,
    destinationName: destinationName,
    files: files ?? this.files,
    fileCount: fileCount,
    totalBytes: totalBytes,
    stored: stored,
    expiresAt: expiresAt,
    generation: generation,
  );
}

/// A team's request to sync its config to one of the person's own machines ("Waiting for you").
@immutable
class ConfigTeamSyncRequest {
  const ConfigTeamSyncRequest({
    required this.machineId,
    this.machineName = '',
    this.teamId = '',
    this.teamName = '',
    required this.repositoryId,
    this.repositoryName = '',
    this.branch = '',
    this.changed = false,
  });

  factory ConfigTeamSyncRequest.fromJson(Json j) => ConfigTeamSyncRequest(
    machineId: asText(j['machineId']) ?? '',
    machineName: asText(j['machineName']) ?? '',
    teamId: asText(j['teamId']) ?? '',
    teamName: asText(j['teamName']) ?? '',
    repositoryId: asText(j['repositoryId']) ?? '',
    repositoryName: asText(j['repositoryName']) ?? '',
    branch: asText(j['branch']) ?? '',
    changed: j['changed'] == true,
  );

  final String machineId;
  final String machineName;
  final String teamId;
  final String teamName;
  final String repositoryId;
  final String repositoryName;
  final String branch;
  final bool changed;

  String get details => '$machineName · $teamName · $repositoryName';
}

enum ServerTransferState { sending, paused, failed }

/// A transfer between machines that the server tracks ("Transfers" on the console's Files page).
@immutable
class ServerTransfer {
  const ServerTransfer({
    required this.id,
    this.files = const [],
    this.fileCount = 1,
    this.sourceName = '',
    this.destinationName = '',
    this.committedBytes = 0,
    this.totalBytes = -1,
    this.state = ServerTransferState.sending,
    this.pauseReason,
    this.holderName = '',
    this.outgoing = false,
    this.canCancel = false,
    this.phoneId,
  });

  factory ServerTransfer.fromJson(Json j) => ServerTransfer(
    id: asText(j['requestId']) ?? '',
    fileCount: asInt(j['fileCount'], 1),
    sourceName: asText(j['sourceMachineName']) ?? '',
    destinationName: asText(j['destinationMachineName']) ?? '',
    committedBytes: asInt(j['committedBytes']),
    totalBytes: asInt(j['totalBytes'], -1),
    state: ServerTransferState.values.firstWhere(
      (s) => s.name == j['state'],
      orElse: () => ServerTransferState.sending,
    ),
    pauseReason: asText(j['pauseReason']),
    holderName: asText(j['holderName']) ?? '',
    outgoing: j['outgoing'] == true,
    canCancel: j['canCancel'] == true,
    phoneId: asText(j['phoneId']),
  );

  final String id;
  final FileNames files;
  final int fileCount;
  final String sourceName;
  final String destinationName;
  final int committedBytes;
  final int totalBytes;
  final ServerTransferState state;
  final String? pauseReason;

  /// The machine that keeps the files while [destinationName] is offline; empty when storage does.
  final String holderName;
  final bool outgoing;

  /// It waits and is the user's to take back.
  final bool canCancel;

  /// The user's phone it waits for, when it is one.
  final String? phoneId;

  String get title => filesTitle(files, fileCount, totalBytes);

  ServerTransfer withFiles(FileNames? files) => ServerTransfer(
    id: id,
    files: files ?? this.files,
    fileCount: fileCount,
    sourceName: sourceName,
    destinationName: destinationName,
    committedBytes: committedBytes,
    totalBytes: totalBytes,
    state: state,
    pauseReason: pauseReason,
    holderName: holderName,
    outgoing: outgoing,
    canCancel: canCancel,
    phoneId: phoneId,
  );

  double? get progress => totalBytes > 0
      ? (committedBytes / totalBytes).clamp(0.0, 1.0).toDouble()
      : null;
}

/// The account's file transfer mode (console: Settings, File transfers).
enum TransferMode {
  automatic(
    'Automatic',
    'Files up to 2 GB. Relays are used when machines can’t connect directly.',
  ),
  unlimited(
    'Unlimited',
    'Files of any size. Only over a direct connection or your own relays.',
  );

  const TransferMode(this.label, this.detail);

  final String label;
  final String detail;
}

/// The link lifetimes the console offers when sharing an Inbox file.
const shareLifetimeHours = [1, 8, 24];
