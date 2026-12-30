# Security policy

## Supported versions

The target for the first public release is **v0.1.0**. There is no public release yet. Until one is published, use the [source instructions](docs/guide/install.md) with a new instance. After that, verify the release and its image digest together.

| Version | Security fixes |
| --- | --- |
| Latest public `v0.1.x` after the first public release | Yes |
| Builds made before the first public release | No. Preserve the data and keys and check [database compatibility](docs/guide/upgrade-and-backup.md) first. |

## Reporting a vulnerability

Report privately through GitHub: open the repository's **Security** tab and choose **Report a vulnerability**. Do not open a public issue, pull request or discussion for a suspected vulnerability.

Include the Tollarch version (`tollarch-server version`, the source revision or the image digest), how it is deployed (Compose, Helm, binary), the steps to reproduce and what an attacker gains. Never send real provider keys, personal keys, session cookies or prompt contents; use placeholders or freshly revoked keys.

You should get an acknowledgement within 7 days. Fixes are released as a patch version and described in its [release notes](https://github.com/caoergou/tollarch/releases) once users can upgrade. Steps that an operator has to take are in the [upgrade guide](docs/guide/upgrade-and-backup.md#steps-for-each-release).

## In scope

- Bypassing authentication, group mapping or administrator checks
- Reading or using another member's keys, usage or sessions
- Recovering sealed provider credentials or the sealing key
- Spending beyond a configured cap, or charging one member's spend to another
- Prompt or reply text written to disk or logs by the core gateway
- Outbound secret redaction leaking the original value to an upstream

## Out of scope

- Findings that need administrator access, or access to the host, data volume or sealing key
- Limitations already listed in [docs/known-limitations.md](docs/known-limitations.md)
