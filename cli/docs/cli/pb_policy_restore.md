## pb policy restore

Restore an earlier policy version

### Synopsis

Save an earlier policy version as the new current version. The history keeps
every version, so a restore can itself be undone. When the restore changes
anyone's access, the changes are printed and must be confirmed; --yes confirms
them without asking. pb policy versions lists the versions.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb policy restore <version> [flags]
```

### Examples

```
  pb policy restore 3
  pb policy restore 3 --yes --message "undo"
```

### Options

```
  -h, --help             help for restore
      --message string   describe the restore in the version history
      --yes              confirm the printed access changes without asking
```

### SEE ALSO

* [pb policy](pb_policy.md)	 - Read, test and change the workspace access policy

