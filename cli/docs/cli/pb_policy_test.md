## pb policy test

Validate a policy file and run its tests

### Synopsis

Validate a policy file on the server without saving it, run the tests it
contains and print errors, test results and the access changes against the
saved policy. Without a file, the saved policy is tested. The command exits
with status 0 only when the policy is valid and every test passes.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb policy test [file] [flags]
```

### Examples

```
  pb policy test
  pb policy test policy.jsonc
```

### Options

```
  -h, --help   help for test
```

### SEE ALSO

* [pb policy](pb_policy.md)	 - Read, test and change the workspace access policy

