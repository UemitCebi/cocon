# Security policy

cocon runs other people's workflows, holds their credentials and separates
tenants in one database, so security reports are the most welcome kind of
contribution.

## Reporting a vulnerability

**Do not open a public issue.** Report privately through GitHub:
[Security → Report a vulnerability](https://github.com/UemitCebi/cocon/security/advisories/new).

Please include the version (`cocon version`), how cocon is installed, the
steps to reproduce and what an attacker gains. A proof of concept against
your own installation is ideal; never test against installations you do
not own.

cocon is maintained by a small team. You can expect an acknowledgement
within 7 days and an assessment with a planned fix within 30 days. We fix
in a private fork, publish a GitHub security advisory (with a CVE where it
applies) together with the release, and credit you unless you prefer
otherwise. Please give us until the fix is released, or 90 days, whichever
comes first, before disclosing.

## Supported versions

cocon is pre-1.0. Security fixes go into the latest release and `main`;
older releases are not patched. Pin a version and upgrade when an advisory
is published (watch the repository's releases).

## What is in scope

The [threat model](docs/architecture/threat-model.md) describes the trust
boundaries, controls and residual risks. The [SPEC](docs/SPEC.md) and
its ADRs record the design. These areas matter most for reports.

- **Tenant isolation:** reading or changing another tenant's data
  (row-level security, [ADR 0004](docs/decisions/0004-multi-tenancy-rls.md), [ADR 0047](docs/decisions/0047-rls-role-policies.md)).
- **Credentials:** disclosure of decrypted credentials, or of secrets in
  outputs, errors or logs despite redaction ([ADR 0018](docs/decisions/0018-credentials-and-outbound-http.md)).
- **Outbound network guard:** making a node reach internal, loopback,
  link-local or other blocked ranges without `COCON_HTTP_ALLOWED_CIDRS`.
- **Code node sandbox:** escaping the JavaScript sandbox, or reaching the
  host, network or other executions from user code.
- **Authentication and authorization:** token or session bypass, an agent
  token exceeding its capabilities or project, approval bypass, webhook
  authentication bypass.
- **The published artifacts:** the image `ghcr.io/uemitcebi/cocon`, its
  signatures and provenance, and the deployment bundles in `deploy/`.

## Out of scope

- The development `compose.yaml` at the repository root (fixed passwords
  and a public master key, documented as development-only).
- Findings that need an operator to weaken documented settings (a
  superuser database role, a public metrics port, broad
  `COCON_HTTP_ALLOWED_CIDRS`), or access to the master key or the host.
- Denial of service by sheer volume without amplification; missing rate
  limits on authenticated endpoints.
- Vulnerabilities in dependencies without a way to exploit them in cocon
  (report those upstream; Dependabot tracks updates).

## Hardening

The operator checklist is in the
[operations guide](docs/guides/operations.md#before-production-checklist).
