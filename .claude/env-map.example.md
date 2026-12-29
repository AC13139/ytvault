# Environment Map — public template

This file is **tracked** and contains **no real values**. It defines the token
vocabulary that is used in GitHub issues, comments, pull requests, READMEs and
wiki pages.

The real values live in `.claude/env-map.local.md`, which is **git-ignored**
and never leaves the machine. The sanitization gate
(`.claude/hooks/gh_sanitize_guard.py`) reads the local map at runtime and
blocks any outbound payload that contains one of those values.

## Token vocabulary

Use these tokens in every outbound artifact. Never substitute the real value.

```text
${PRIMARY_HOST}     = <the host that runs YtVault in production>
${NAS_IP}           = <the LAN address of the NAS / media host>
${DEFAULT_GATEWAY}  = <the container's default gateway on the LAN>
${ROUTER_A}         = <an alternative LAN gateway>
${ROUTER_B}         = <another alternative LAN gateway>
${LOCAL_DOMAIN}     = <the internal DNS suffix used on the LAN>
${DATA_ROOT}        = <the YtVault data directory on the host>
${MONITOR_HOME}     = <the external production-monitor working directory>
${MONITOR_NAME}     = <the production-monitor project name>
${USER_HOME}        = <the local user home directory>
```

## Rules

1. Every GitHub issue, comment, PR body, README section and wiki page uses the
   tokens above — never the value they stand for.
2. Paths are written **repo-relative** (`cookie-sync/docs/NAS-YTVAULT.md`),
   never absolute (`/home/...`, `/Users/...`, `C:\Users\...`).
3. Documentation examples use the RFC 5737 documentation ranges:
   `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` — or a `<PLACEHOLDER>`.
   These ranges are reserved for documentation and are never routable.
4. Never include real media filenames, video titles, YouTube video IDs, task or
   media IDs, cookie contents, API tokens, or personal email addresses.
5. Stack traces and logs are scrubbed before posting: keep the error class and
   the repo-relative symbol that failed, drop everything else.

## Local map format (for `.claude/env-map.local.md`)

The local map uses one `TOKEN = value` pair per line. The gate parses exactly
this shape, so keep it flat — no tables, no wrapping:

```text
# .claude/env-map.local.md  (git-ignored — never commit, never paste outbound)
${PRIMARY_HOST}    = <value>
${NAS_IP}          = <value>
${DEFAULT_GATEWAY} = <value>
${LOCAL_DOMAIN}    = <value>
${DATA_ROOT}       = <value>
${MONITOR_HOME}    = <value>
${USER_HOME}       = <value>
```

Values that look like placeholders (`<...>`) are ignored by the gate, so it is
safe to leave a token unmapped while it is still being determined.
