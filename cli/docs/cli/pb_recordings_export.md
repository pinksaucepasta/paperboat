## pb recordings export

Write a recording as an asciicast v2 file

### Synopsis

Write one recording as an asciicast v2 file that standard players read. -o names the file;
without it the recording goes to standard output. The file is created readable by you only and
an existing file is never overwritten; a partial file is removed if the export fails. Like a
replay, the export is audited and needs your unlocked ENV vault. A whole copy
in the bucket is read first, else the machine's. --archive reads what the bucket holds of a
recording that is not all there, for when the machine is offline.

On a server without plans the bucket is the server's own storage.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recordings export <recording-id> [flags]
```

### Examples

```
  pb recordings export rec_abc123 -o session.cast
  pb recordings export rec_abc123 --archive > session.cast
```

### Options

```
      --archive         read what the bucket holds, also when it is not the whole recording
  -h, --help            help for export
  -o, --output string   file to write; standard output when omitted
```

### SEE ALSO

* [pb recordings](pb_recordings.md)	 - List and replay terminal recordings

