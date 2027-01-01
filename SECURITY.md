# Security

## Report a vulnerability

Report it privately, never in a public issue or pull request:

- through [GitHub's private report](https://github.com/pinksaucepasta/paperboat/security/advisories/new), or
- by email to contact@paperboat.cloud, with "Security" in the subject.

Useful in a report: the part and version (`pb version`), your system, what an attacker needs beforehand, the steps to reproduce it, and what it
makes possible. An incomplete report is welcome too. If you are not sure whether something is a security problem, report it privately.

## What happens then

We confirm that we received it, look into it, and agree with you when the details are published. The published advisory names the
affected versions and, unless you would rather not, you.

Test with your own account, machines and servers only. Do not open, change or copy other people's data, and do not disturb the
service for others.

## Supported versions

Only the latest release gets security fixes. `pb` updates itself; `pbh update` updates a self-hosted server.

## What Paperboat protects

The [threat model](cli/docs/threat-model.md) says what is trusted and what each server can see.
