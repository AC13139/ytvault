#!/usr/bin/env python3
"""Repo-local outbound sanitization gate for YtVault.

Blocks GitHub *write* operations whose payload would leak private
infrastructure data (RFC 1918 addresses, LAN hostnames, local user paths,
personal emails, API tokens, media identifiers) into a public repository.

Modes
-----
PreToolUse hook (default)
    Reads the Claude Code hook payload as JSON on stdin:

        {"tool_name": "Bash", "tool_input": {"command": "gh issue create ..."}}

    Exit 0 -> allow. Exit 2 -> block, with a remediation message on stderr.
    The hook never fails open: an unexpected error exits 2.

Filesystem scan
    Scans files against the same rules (used by CI):

        python3 gh_sanitize_guard.py --scan-path .
        python3 gh_sanitize_guard.py --scan-path . --config <rules.toml>

    Exit 0 -> clean. Exit 2 -> findings printed to stdout.

What is intercepted
-------------------
  * Bash: every `gh` invocation (including /usr/bin/gh) whose group is a
    write (issue/pr/release/gist/repo/label create|comment|edit), `gh api`
    writes, and curl/wget writes against the GitHub API.
  * MCP: `mcp__github__*` tools that write (create/update/add/edit/...),
    or that carry a body/content/title field.
  * Write/Edit/MultiEdit: content written into a file of this repository.

What is NOT intercepted
-----------------------
  * `git`, `tea`, curl-to-Gitea and every other local command.
  * `gh` read commands (`list`, `view`, `status`, ...).
  * The git-ignored files that are allowed to hold the machine's real values.

Configuration
-------------
  .claude/patterns/outbound-patterns.toml  tracked, generic rules + allowlist
  .claude/patterns/local.toml               git-ignored, local banned values
  .claude/env-map.local.md                  git-ignored, TOKEN = value map
"""

from __future__ import annotations

import base64
import json
import os
import re
import sys
from pathlib import Path

try:
    import tomllib
except ModuleNotFoundError:  # pragma: no cover - Python < 3.11
    tomllib = None  # type: ignore[assignment]

MAX_SNIPPET = 160
MAX_FILE_BYTES = 4 * 1024 * 1024
MAX_TEXT_SOURCES = 24

SKIP_DIRS = {
    ".git",
    "node_modules",
    "dist",
    "build",
    "vendor",
    "coverage",
    "bin",
    "data",
    ".venv",
    "venv",
    "__pycache__",
    ".pytest_cache",
    ".tmp",
    "tmp",
}

# Files that hold local secrets by design and are therefore never scanned.
SKIP_FILES = {
    ".claude/env-map.local.md",
    ".claude/patterns/local.toml",
    ".claude/settings.local.json",
}

# Files whose *whole* content is exempt from every rule (they document the
# forbidden patterns on purpose).
EXEMPT_FILES = {
    ".claude/env-map.example.md",
    "CLAUDE.md",
}

# Files that are allowed to contain the machine's real values.
LOCAL_VALUE_FILES = {
    ".claude/env-map.local.md",
    ".claude/patterns/local.toml",
}

GH_GROUPS = {"issue", "pr", "release", "gist", "api", "repo", "label", "secret", "variable"}
GH_WRITE_SUBCOMMANDS = {
    "create",
    "comment",
    "edit",
    "update",
    "replace",
    "close",
    "reopen",
    "upload",
    "set",
}

# Hosts that serve the GitHub API — a write to any of them is an outbound
# GitHub write, no matter which client is used.
GITHUB_API_HOSTS = (
    "api.github.com",
    "github.com",
    "gist.github.com",
    "uploads.github.com",
    "raw.githubusercontent.com",
)

# Tools that can talk to the GitHub API directly.
HTTP_CLIENTS = ("curl", "wget", "http", "httpie", "xh")

# Rules that only match addresses; exempt paths skip these and nothing else.
ADDRESS_RULE_IDS = {
    "private-ipv4",
    "link-local-ipv4",
    "cgnat-ipv4",
    "ipv6-ula",
    "ipv6-link-local",
}

# gh flags that carry an inline value.
CONTENT_FLAGS = {
    "--body": "inline",
    "-b": "inline",
    "--notes": "inline",
    "--note": "inline",
    "--desc": "inline",
    "-d": "inline",
    "--comment": "inline",
    "--title": "inline",
    "-t": "inline",
    "--description": "inline",
    "--body-file": "file",
    "-B": "file",
    "--notes-file": "file",
    "--title-file": "file",
    "-T": "file",
    "--input": "file",
    "-f": "field",
    "-F": "field",
    "--raw-field": "field",
}

# gh flags that consume the following token as their value.
VALUE_FLAGS = {
    "--repo",
    "-R",
    "--hostname",
    "--jq",
    "--json",
    "--template",
    "-t",
    "--label",
    "-L",
    "--assignee",
    "-A",
    "--milestone",
    "-m",
    "--project",
    "--author",
    "--reviewer",
    "--method",
    "-X",
}

# MCP tools whose name contains one of these verbs write to GitHub.
MCP_WRITE_VERBS = (
    "create",
    "update",
    "add",
    "edit",
    "comment",
    "delete",
    "set",
    "write",
    "put",
    "post",
    "patch",
    "merge",
    "close",
    "reopen",
    "replace",
    "upload",
    "review",
)

# MCP tools whose name contains one of these verbs only read.
MCP_READ_VERBS = ("get", "list", "view", "read", "search", "fetch", "query", "check")

# MCP tool input keys that carry a payload.
MCP_BODY_KEYS = ("body", "content", "text", "message", "comment", "title", "description")


# ---------------------------------------------------------------------------
# Configuration loading
# ---------------------------------------------------------------------------


class ConfigError(Exception):
    """Raised when the pattern configuration cannot be loaded."""


class Rule:
    __slots__ = ("description", "excepts", "id", "regex")

    def __init__(self, rid: str, description: str, regex: str, excepts: list[str]):
        self.id = rid
        self.description = description
        self.regex = re.compile(regex)
        self.excepts = excepts


class Config:
    def __init__(self) -> None:
        self.rules: list[Rule] = []
        self.allow_literals: set[str] = set()
        self.allow_domains: set[str] = set()
        self.address_exempt_paths: set[str] = set()
        self.exempt_files: set[str] = set()
        self.allow_regexes: list[re.Pattern[str]] = []
        self.banned_values: set[str] = set()
        self.banned_domains: set[str] = set()


def project_dir() -> Path:
    env = os.environ.get("CLAUDE_PROJECT_DIR")
    if env:
        return Path(env).resolve()
    # .claude/hooks/gh_sanitize_guard.py -> repo root
    return Path(__file__).resolve().parent.parent.parent


def _load_toml(path: Path) -> dict:
    if not path.is_file():
        raise ConfigError(f"pattern file not found: {path}")
    if tomllib is None:
        raise ConfigError("tomllib unavailable (Python 3.11+ required)")
    try:
        with path.open("rb") as fh:
            return tomllib.load(fh)
    except Exception as exc:
        raise ConfigError(f"cannot parse {path}: {exc}") from exc


TOKEN_RE = re.compile(r"\$\{([A-Za-z0-9_]+)\}\s*=\s*(\S+)")


def _values_from_env_map(path: Path) -> set[str]:
    """Extract the banned literal values from the local TOKEN = value map."""
    values: set[str] = set()
    if not path.is_file():
        return values
    try:
        text = path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return values
    for match in TOKEN_RE.finditer(text):
        value = match.group(2).strip().strip("`\"',")
        if not value or value.startswith("<") or "${" in value:
            continue  # placeholder, not a real value
        values.add(value)
    return values


def load_config(root: Path, config_path: Path | None = None) -> Config:
    cfg = Config()
    base_path = config_path or (root / ".claude" / "patterns" / "outbound-patterns.toml")
    base = _load_toml(base_path)

    for entry in base.get("rule", []):
        cfg.rules.append(
            Rule(
                rid=str(entry.get("id", "unnamed-rule")),
                description=str(entry.get("description", "")),
                regex=str(entry.get("regex", r"(?!)")),
                excepts=[str(x) for x in entry.get("except", [])],
            )
        )

    allow = base.get("allow", {})
    cfg.allow_literals = {str(x) for x in allow.get("literals", [])}
    cfg.allow_domains = {str(x).lower() for x in allow.get("domains", [])}
    cfg.address_exempt_paths = {str(x) for x in allow.get("address_exempt_paths", [])}
    cfg.exempt_files = {str(x) for x in allow.get("exempt_files", [])} | EXEMPT_FILES

    for pattern in base.get("allow_regex", {}).get("patterns", []):
        cfg.allow_regexes.append(re.compile(str(pattern)))

    # Local (git-ignored) additions.
    local_path = root / ".claude" / "patterns" / "local.toml"
    if local_path.is_file():
        local = _load_toml(local_path)
        cfg.banned_values |= {str(x) for x in local.get("banned_values", [])}
        cfg.banned_domains |= {str(x).lower() for x in local.get("banned_domains", [])}

    cfg.banned_values |= _values_from_env_map(root / ".claude" / "env-map.local.md")
    cfg.banned_values = {v for v in cfg.banned_values if v and not v.startswith("<")}
    return cfg


# ---------------------------------------------------------------------------
# Findings
# ---------------------------------------------------------------------------


class Finding:
    __slots__ = ("context", "description", "match", "rule")

    def __init__(self, rule: str, description: str, match: str, context: str = ""):
        self.rule = rule
        self.description = description
        self.match = match
        self.context = context

    def as_dict(self) -> dict:
        return {
            "rule": self.rule,
            "description": self.description,
            "match": self.match,
            "context": self.context,
        }


def redact(value: str) -> str:
    """Mask a finding without echoing the secret.

    Every alphanumeric character is replaced, so no part of the original
    value survives — not even a short one. Structural characters (dots,
    slashes, separators) are kept so the shape of the value stays visible.
    """
    if not value:
        return value
    return "".join("x" if ch.isalnum() else ch for ch in value)


def _email_domain(fragment: str) -> str:
    if "@" not in fragment:
        return ""
    return fragment.rsplit("@", 1)[-1].lower()


def _fragment_allowed(cfg: Config, fragment: str) -> bool:
    """Allowlist check applied to the matched value itself.

    The surrounding context is deliberately *not* consulted: a placeholder
    word next to a real value must not launder that value.
    """
    for rx in cfg.allow_regexes:
        if rx.search(fragment):
            return True
    return False


def scan_text(cfg: Config, text: str, path: str | None = None) -> list[Finding]:
    """Return every finding in `text`."""
    findings: list[Finding] = []
    if path and path in cfg.exempt_files:
        return findings
    address_exempt = bool(path) and path in cfg.address_exempt_paths

    for rule in cfg.rules:
        if address_exempt and rule.id in ADDRESS_RULE_IDS:
            continue
        for match in rule.regex.finditer(text):
            fragment = match.group(0)
            if fragment in rule.excepts:
                continue
            if fragment in cfg.allow_literals:
                continue
            if rule.id.endswith("email"):
                domain = _email_domain(fragment)
                if domain and any(
                    domain == d or domain.endswith("." + d) for d in cfg.allow_domains
                ):
                    continue
            if _fragment_allowed(cfg, fragment):
                continue
            start = max(0, match.start() - 40)
            end = min(len(text), match.end() + 40)
            findings.append(
                Finding(rule.id, rule.description, fragment, text[start:end])
            )

    # Banned literals / domains from the git-ignored local configuration.
    for value in sorted(cfg.banned_values, key=len, reverse=True):
        if not value:
            continue
        index = text.find(value)
        while index != -1:
            if not _fragment_allowed(cfg, value):
                start = max(0, index - 40)
                end = min(len(text), index + len(value) + 40)
                findings.append(
                    Finding(
                        "banned-literal",
                        "value from the local environment map",
                        value,
                        text[start:end],
                    )
                )
                break  # one finding per distinct value is enough
            index = text.find(value, index + 1)

    for domain in sorted(cfg.banned_domains):
        if not domain:
            continue
        if domain.lower() in text.lower():
            findings.append(
                Finding(
                    "banned-domain",
                    "internal domain from the local configuration",
                    domain,
                    domain,
                )
            )

    return findings


# ---------------------------------------------------------------------------
# Shell parsing helpers
# ---------------------------------------------------------------------------


class Token(str):
    """A shell token that remembers how each character was quoted.

    `quote_map` holds one character per token character: "s" for a
    single-quoted region (literal), "d" for a double-quoted region and "p"
    for an unquoted region (both expandable by the shell).
    """

    __slots__ = ("quote_map",)

    def __new__(cls, value: str, quote_map: str = "") -> Token:  # noqa: PYI034
        obj = super().__new__(cls, value)
        obj.quote_map = quote_map or "p" * len(value)
        return obj

    def is_literal(self, start: int = 0) -> bool:
        """True when every character from `start` was single-quoted."""
        if start >= len(self.quote_map):
            return True
        return all(kind == "s" for kind in self.quote_map[start:])


def tokenize(command: str) -> list[Token]:
    """Split a shell command into tokens, honouring quotes."""
    tokens: list[Token] = []
    current: list[str] = []
    kinds: list[str] = []
    quote: str | None = None
    i = 0
    n = len(command)
    while i < n:
        ch = command[i]
        if quote:
            if ch == quote:
                quote = None
            elif ch == "\\" and quote == '"' and i + 1 < n and command[i + 1] in '$`"\\\n':
                # Inside double quotes a backslash only escapes these.
                i += 1
                current.append(command[i])
                kinds.append("d")
            else:
                current.append(ch)
                kinds.append("s" if quote == "'" else "d")
            i += 1
            continue
        if ch in ("'", '"'):
            quote = ch
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            i += 1
            current.append(command[i])
            kinds.append("p")
            i += 1
            continue
        if ch in ";&|":
            # An unquoted shell operator separates tokens.
            if current:
                tokens.append(Token("".join(current), "".join(kinds)))
                current = []
                kinds = []
            tokens.append(Token(ch, "p"))
            i += 1
            continue
        if ch.isspace():
            if current:
                tokens.append(Token("".join(current), "".join(kinds)))
                current = []
                kinds = []
            i += 1
            continue
        current.append(ch)
        kinds.append("p")
        i += 1
    if current:
        tokens.append(Token("".join(current), "".join(kinds)))
    return tokens


def _is_gh(token: str) -> bool:
    return os.path.basename(token) in ("gh", "gh.exe")


def _gh_indices(tokens: list[str]) -> list[int]:
    """Every position where a `gh` executable is invoked.

    All occurrences are analysed: `gh pr view 1 && gh issue create ...`
    writes to GitHub even though the first invocation is a read.
    """
    return [index for index, token in enumerate(tokens) if _is_gh(token)]


def extract_heredocs(command: str) -> list[tuple[str, bool]]:
    """Return (body, quoted) for every heredoc in the command.

    A quoted delimiter (<<'EOF') makes the body literal; an unquoted one
    lets the shell expand it.
    """
    bodies: list[tuple[str, bool]] = []
    lines = command.split("\n")
    i = 0
    while i < len(lines):
        match = re.search(r"<<-?\s*(['\"]?)([A-Za-z_][A-Za-z0-9_]*)\1", lines[i])
        if not match:
            i += 1
            continue
        delimiter = match.group(2)
        body: list[str] = []
        j = i + 1
        while j < len(lines) and lines[j].strip() != delimiter:
            body.append(lines[j])
            j += 1
        bodies.append(("\n".join(body), bool(match.group(1))))
        i = j + 1
    return bodies


PATH_TOKEN_RE = re.compile(r"^(?:\.{0,2}/|~/|[A-Za-z]:\\)")


def _looks_like_path(token: str) -> bool:
    if not token or token.startswith("-"):
        return False
    if "://" in token:
        return False
    if PATH_TOKEN_RE.match(token):
        return True
    return token.endswith((".md", ".txt", ".json", ".yml", ".yaml", ".toml", ".sh", ".env"))


def _read_text_file(path_text: str) -> str:
    try:
        path = Path(path_text).expanduser()
        if not path.is_file():
            return ""
        if path.stat().st_size > MAX_FILE_BYTES:
            return ""
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def _substitution_sources(command: str) -> list[str]:
    """Files pulled into the payload through command substitution.

        --body "$(cat notes.md)"   --body "`cat notes.md`"   --body "$(<notes.md)"
    """
    sources: list[str] = []
    patterns = (
        r"\$\(\s*(?:cat|head|tail|sed|awk|less|more|tee|sort|grep)\s+([^)\s;|]+)",
        r"\$\(\s*<\s*([^)\s;|]+)",
        r"`\s*(?:cat|head|tail|sed|awk|less|more|tee|sort|grep)\s+([^`\s;|]+)",
        r"`\s*<\s*([^`\s;|]+)",
    )
    for pattern in patterns:
        for match in re.finditer(pattern, command):
            candidate = match.group(1).strip("\"'")
            if candidate and candidate not in sources:
                sources.append(candidate)
    return sources


def _pipe_sources(command: str) -> list[str]:
    """Files whose content is piped into the command.

    Only the command immediately before each pipe counts. Splitting the whole
    shell string on "|" would glue later commands into one segment and pick up
    unrelated paths such as /dev/null.
    """
    tokens = tokenize(command)
    sources: list[str] = []
    separators = {"|", ";", "&", "&&", "||"}

    for i, token in enumerate(tokens):
        if token == "|":
            start = 0
            for j in range(i - 1, -1, -1):
                if tokens[j] in separators:
                    start = j + 1
                    break
            segment = tokens[start:i]
            if not segment:
                continue
            head = str(segment[0])
            if head not in (
                "cat",
                "tee",
                "head",
                "tail",
                "sed",
                "awk",
                "less",
                "more",
                "sort",
                "grep",
            ):
                continue
            for candidate in reversed(segment[1:]):
                if candidate.startswith("-"):
                    continue
                if _looks_like_path(candidate):
                    sources.append(str(candidate))
                    break

        # `cmd < file` feeds a file into the command.
        if token == "<" and i + 1 < len(tokens):
            candidate = str(tokens[i + 1])
            if _looks_like_path(candidate):
                sources.append(candidate)

    return sources


BASE64_RE = re.compile(r"[A-Za-z0-9+/]{12,}={0,2}")
HEX_RE = re.compile(r"(?:[0-9a-fA-F]{2}){12,}")


def _decoded_variants(text: str) -> list[str]:
    """Decoded forms of base64 / hex blobs inside a payload.

    `gh api ... -f content="$(base64 file)"` writes a README; the decoded
    bytes are what ends up on GitHub, so they have to be checked too.
    """
    variants: list[str] = []
    for match in BASE64_RE.finditer(text):
        chunk = match.group(0)
        try:
            raw = base64.b64decode(chunk + "=" * (-len(chunk) % 4), validate=True)
        except Exception:  # noqa: BLE001, S112 - not valid base64, skip it
            continue
        try:
            decoded = raw.decode("utf-8")
        except UnicodeDecodeError:
            continue
        if decoded.isprintable() or "\n" in decoded:
            variants.append(decoded)
    for match in HEX_RE.finditer(text):
        try:
            variants.append(bytes.fromhex(match.group(0)).decode("utf-8"))
        except (ValueError, UnicodeDecodeError):
            continue
    return variants


# ---------------------------------------------------------------------------
# GitHub write detection
# ---------------------------------------------------------------------------


def _api_is_write(tokens: list[str]) -> bool:
    method = ""
    for i, token in enumerate(tokens):
        if token in ("-X", "--method") and i + 1 < len(tokens):
            method = tokens[i + 1].upper()
        elif token.startswith("--method="):
            method = token.split("=", 1)[1].upper()
        elif token.startswith("-X") and len(token) > 2:
            method = token[2:].upper()
    if method in ("POST", "PATCH", "PUT", "DELETE"):
        return True
    if method:
        return False
    # gh api defaults to GET, but any field (-f/-F/--raw-field) makes it a write.
    for i, token in enumerate(tokens):
        if token in ("-f", "-F", "--raw-field") and i + 1 < len(tokens):
            return True
        if token.startswith(("--raw-field=", "-f=", "-F=")):
            return True
    return False


def _group_and_sub(rest: list[str]) -> tuple[str, str]:
    """The gh group and sub-command of an invocation, skipping global flags."""
    group = ""
    sub = ""
    i = 0
    while i < len(rest):
        token = rest[i]
        if token.startswith("-"):
            if token in VALUE_FLAGS and i + 1 < len(rest):
                i += 2
                continue
            i += 1
            continue
        if not group and token in GH_GROUPS:
            group = token
            i += 1
            continue
        if group and not sub:
            sub = token
            break
        i += 1
    return group, sub


def _positional_args(rest: list[str]) -> list[str]:
    """Positional arguments of a gh invocation (after group and sub-command)."""
    positional: list[str] = []
    non_flag_index = 0
    i = 0
    while i < len(rest):
        token = rest[i]
        if token.startswith("-"):
            if token in VALUE_FLAGS and i + 1 < len(rest):
                i += 2
                continue
            i += 1
            continue
        non_flag_index += 1
        if non_flag_index > 2:
            positional.append(token)
        i += 1
    return positional


SINGLE_QUOTE_RE = re.compile(r"'[^']*'")
SUBSTITUTION_RE = re.compile(r"\$\(|`|<\(")
RESOLVED_SUB_RE = re.compile(
    r"\$\(\s*(?:cat|head|tail|sed|awk|less|more|tee|sort|grep)\s+[^)\s;|]+\s*\)"
    r"|\$\(\s*<\s*[^)\s;|]+\s*\)"
    r"|`\s*(?:cat|head|tail|sed|awk|less|more|tee|sort|grep)\s+[^`\s;|]+\s*`"
    r"|`\s*<\s*[^`\s;|]+\s*`"
)
VARIABLE_RE = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)[^}]*\}|\$([A-Za-z_][A-Za-z0-9_]*)")
ASSIGNMENT_RE = re.compile(
    r'(?:^|[\s;&|])([A-Za-z_][A-Za-z0-9_]*)=(?:"([^"]*)"|\'([^\']*)\'|(\S+))'
)


def _assignments(tokens: list[Token]) -> dict[str, tuple[str, bool]]:
    """`VAR=value` assignments of a command, with a literal flag.

    A single-quoted assignment is literal; a double-quoted or unquoted one
    is expanded by the shell and therefore not verifiable.
    """
    found: dict[str, tuple[str, bool]] = {}
    for token in tokens:
        match = re.match(r"^([A-Za-z_][A-Za-z0-9_]*)=(.*)$", token)
        if not match:
            continue
        name = match.group(1)
        found[name] = (match.group(2), token.is_literal(len(name) + 1))
    return found


def _expandable_view(text: str, quote_map: str) -> str:
    """The part of a token the shell would expand.

    Single-quoted characters are literal, so they are blanked out.
    """
    return "".join(
        " " if kind == "s" else ch for ch, kind in zip(text, quote_map or "p" * len(text))
    )


def _resolve_expansions(
    text: str, assignments: dict[str, tuple[str, bool]], *, for_check: bool = False
) -> str:
    """Replace `$NAME` / `${NAME}` with the value assigned in the same command.

    Only literal (single-quoted) assignments are substituted; an expandable
    assignment keeps its `$NAME`, which the expansion check then rejects.
    With `for_check`, a literal assignment is replaced by an opaque marker
    instead of its text, because its content is literal and can never be
    expanded by the shell.
    """

    def replace(match: re.Match[str]) -> str:
        name = match.group(1) or match.group(2)
        entry = assignments.get(name)
        if entry is None:
            return match.group(0)
        value, literal = entry
        if not literal:
            return match.group(0)
        return "\x01" if for_check else value

    return VARIABLE_RE.sub(replace, text)


def _analyze_value(
    text: str, quote_map: str, assignments: dict[str, tuple[str, bool]]
) -> tuple[str, bool]:
    """Return (published_text, has_unresolved_expansion) for a payload value."""
    view = _expandable_view(text, quote_map)
    resolved_view = _resolve_expansions(view, assignments, for_check=True)
    unresolved = _unresolved_expansion(resolved_view)
    published = _resolve_expansions(text, assignments)
    return published, unresolved


def _unresolved_expansion(text: str) -> bool:
    """True when `text` contains a shell expansion this gate cannot resolve.

    Single-quoted regions are literal. Command substitutions that read a file
    the gate can also read are resolved elsewhere and therefore fine. Every
    other expansion is unknown at this point, so the payload cannot be
    verified.
    """
    stripped = SINGLE_QUOTE_RE.sub(" ", text)
    if SUBSTITUTION_RE.search(stripped):
        stripped = RESOLVED_SUB_RE.sub(" ", stripped)
        if SUBSTITUTION_RE.search(stripped):
            return True
    return bool(VARIABLE_RE.search(stripped))


def _analyze_gh(tokens: list[Token], rest: list[str], command: str) -> tuple[bool, list[str], list[str], list[str], bool]:
    """Analyse one `gh` invocation.

    Returns (is_write, inline_texts, payload_files, source_files, stdin_used).
    """
    group, sub = _group_and_sub(rest)
    is_write = False
    if group in ("issue", "pr", "release", "gist", "repo", "label", "secret", "variable") and sub in GH_WRITE_SUBCOMMANDS:
        is_write = True
    elif group == "api" and _api_is_write(rest):
        # Any write that goes to the GitHub API is an outbound GitHub write.
        is_write = True
    if not is_write:
        return False, [], [], [], False

    inline: list[str] = []
    payload_files: list[str] = []
    source_files: list[str] = []
    stdin_used = False
    assignments = _assignments(tokens)

    i = 0
    while i < len(rest):
        token = rest[i]
        flag = token
        value = ""
        if token.startswith("--") and "=" in token:
            flag, value = token.split("=", 1)
        elif token.startswith("-") and not token.startswith("--") and len(token) > 2 and token[:2] in ("-b", "-B", "-t", "-f", "-F", "-d", "-T"):
            flag, value = token[:2], token[2:]

        kind = CONTENT_FLAGS.get(flag)
        if kind is None:
            i += 1
            continue

        value_map = ""
        if not value and i + 1 < len(rest):
            value_token = rest[i + 1]
            value = str(value_token)
            value_map = getattr(value_token, "quote_map", "")
            i += 1
        elif value:
            value_map = getattr(rest[i], "quote_map", "")[len(flag) + 1 :]

        if kind == "inline":
            published, unresolved = _analyze_value(value, value_map, assignments)
            inline.append(published)
            if unresolved:
                inline.append("__UNVERIFIABLE_EXPANSION__")
        elif kind == "field":
            # gh api -f key=value  /  -F key=@file
            if "=" in value:
                key, _, field_value = value.partition("=")
                # The quote map of the value part starts after "key=".
                field_map = value_map[len(key) + 1 :] if value_map else ""
                if field_value.startswith("@"):
                    payload_files.append(field_value[1:])
                else:
                    published, unresolved = _analyze_value(
                        field_value, field_map, assignments
                    )
                    inline.append(published)
                    if unresolved:
                        inline.append("__UNVERIFIABLE_EXPANSION__")
            else:
                inline.append(value)
        else:  # file
            if value == "-":
                stdin_used = True
            elif value:
                payload_files.append(value)
        i += 1

    # A `gh api` URL can carry the payload in its query string
    # (…/issues?body=…), so the URL itself is part of the payload.
    if group == "api":
        for token in rest:
            if "://" in token or "?" in token:
                inline.append(token)
            elif token.startswith(("repos/", "orgs/", "user/", "gists/")):
                inline.append(token)
                break

    # `gh gist create <file>` publishes the file content itself; `gh gist
    # create -` reads it from stdin.
    if group == "gist":
        for candidate in _positional_args(rest):
            if candidate == "-":
                stdin_used = True
            elif _looks_like_path(candidate):
                payload_files.append(candidate)

    # `gh release upload <tag> <asset>...` publishes the asset content.
    if group == "release" and sub == "upload":
        payload_files.extend(_positional_args(rest)[1:])

    # Piped / redirected file sources, e.g. `cat notes.md | gh ... --body-file -`
    source_files.extend(_pipe_sources(command))

    # Command substitution can pull a file into the payload without naming it
    # through a content flag: --body "$(cat notes.md)".
    for candidate in _substitution_sources(command):
        if candidate not in source_files:
            source_files.append(candidate)

    return True, inline, payload_files, source_files, stdin_used


def gh_write_payloads(command: str) -> tuple[bool, list[str], list[str], list[str], bool]:
    """Analyse every `gh` invocation in the command."""
    tokens = tokenize(command)
    indices = _gh_indices(tokens)
    if not indices:
        return False, [], [], [], False

    inline: list[str] = []
    payload_files: list[str] = []
    source_files: list[str] = []
    stdin_used = False

    for index in indices:
        rest = tokens[index + 1 :]
        is_write, inv_inline, inv_payload, inv_source, inv_stdin = _analyze_gh(tokens, rest, command)
        if not is_write:
            continue
        inline.extend(inv_inline)
        for candidate in inv_payload:
            if candidate not in payload_files:
                payload_files.append(candidate)
        for candidate in inv_source:
            if candidate not in source_files:
                source_files.append(candidate)
        stdin_used = stdin_used or inv_stdin

    if not inline and not payload_files and not source_files and not stdin_used:
        return False, [], [], [], False
    return True, inline, payload_files, source_files, stdin_used


def _http_client_github_payloads(command: str) -> tuple[bool, list[str], list[str]]:
    """Detect a write to the GitHub API made with curl / wget."""
    tokens = tokenize(command)
    for index, token in enumerate(tokens):
        if os.path.basename(token) not in HTTP_CLIENTS:
            continue
        tail = tokens[index:]
        joined = " ".join(tail)
        if not any(host in joined for host in GITHUB_API_HOSTS):
            continue

        texts: list[str] = []
        files: list[str] = []
        is_write = False
        i = 0
        while i < len(tail):
            current = tail[i]
            if current in ("-X", "--request") and i + 1 < len(tail):
                if tail[i + 1].upper() in ("POST", "PUT", "PATCH", "DELETE"):
                    is_write = True
                i += 2
                continue
            if current.startswith("-X") and current[2:].upper() in ("POST", "PUT", "PATCH", "DELETE"):
                is_write = True
            if current.startswith("--post-file="):
                files.append(current.split("=", 1)[1])
                is_write = True
                i += 1
                continue
            if current.startswith(("--post-data=", "--data=", "--data-binary=", "--data-raw=", "--json=")):
                value = current.split("=", 1)[1]
                if value.startswith("@"):
                    files.append(value[1:])
                else:
                    texts.append(value)
                is_write = True
                i += 1
                continue
            if current == "--post-file" and i + 1 < len(tail):
                files.append(tail[i + 1])
                is_write = True
                i += 2
                continue
            if current in ("-d", "--data", "--data-binary", "--data-raw", "--json", "--post-data") and i + 1 < len(tail):
                value = tail[i + 1]
                if value.startswith("@"):
                    files.append(value[1:])
                else:
                    texts.append(value)
                is_write = True
                i += 2
                continue
            if current in ("-F", "--form", "--upload-file") and i + 1 < len(tail):
                value = tail[i + 1]
                if "=" in value and value.split("=", 1)[1].startswith("@"):
                    files.append(value.split("=", 1)[1][1:])
                else:
                    texts.append(value)
                is_write = True
                i += 2
                continue
            if "github" in current and ("://" in current or current.startswith("/")):
                texts.append(current)
            i += 1

        if is_write:
            return True, texts, files
    return False, [], []


# ---------------------------------------------------------------------------
# Payload collection
# ---------------------------------------------------------------------------


def collect_bash_payloads(command: str) -> tuple[bool, list[str], list[str]]:
    """Return (is_github_write, texts, file_paths) for a bash command."""
    is_write, inline, payload_files, source_files, stdin_used = gh_write_payloads(command)
    if not is_write:
        http_write, http_texts, http_files = _http_client_github_payloads(command)
        if not http_write:
            return False, [], []
        texts = list(http_texts)
        for path_text in http_files:
            content = _read_text_file(path_text)
            if content:
                texts.append(content)
            else:
                texts.append("__UNVERIFIABLE_FILE__")
        return True, texts, http_files

    texts = list(inline)
    heredocs = extract_heredocs(command)
    stdin_content: list[str] = []
    for body, quoted in heredocs:
        texts.append(body)
        stdin_content.append(body)
        if not quoted and _unresolved_expansion(body):
            texts.append("__UNVERIFIABLE_EXPANSION__")

    all_files = payload_files + source_files
    if len(all_files) > MAX_TEXT_SOURCES:
        texts.append("__UNVERIFIABLE_FILE__")
        all_files = all_files[:MAX_TEXT_SOURCES]

    for path_text in all_files:
        content = _read_text_file(path_text)
        if content:
            texts.append(content)
            stdin_content.append(content)
        else:
            # A payload file we cannot read cannot be verified.
            texts.append("__UNVERIFIABLE_FILE__")

    # A stdin-fed payload whose content we cannot read cannot be verified.
    if stdin_used and not stdin_content:
        texts.append("__UNVERIFIABLE_STDIN_PAYLOAD__")

    return True, texts, all_files


def collect_mcp_payloads(tool_name: str, tool_input: dict) -> list[str]:
    """Payload of a GitHub MCP tool that writes."""
    if not tool_name.startswith("mcp__github__"):
        return []
    lowered = tool_name.lower()
    if any(verb in lowered for verb in MCP_READ_VERBS):
        return []  # a read tool never publishes anything
    writes = any(verb in lowered for verb in MCP_WRITE_VERBS)
    if not writes:
        for key in MCP_BODY_KEYS:
            if key in tool_input:
                writes = True
                break
    if not writes:
        return []

    texts: list[str] = []

    def walk(value) -> None:
        if isinstance(value, str):
            if value.strip():
                texts.append(value)
        elif isinstance(value, dict):
            for item in value.values():
                walk(item)
        elif isinstance(value, list):
            for item in value:
                walk(item)

    walk(tool_input)
    return texts


def collect_file_payloads(tool_name: str, tool_input: dict, root: Path) -> tuple[bool, list[str], str]:
    """Content a Write/Edit tool is about to put into a file of this repo."""
    if tool_name not in ("Write", "Edit", "MultiEdit", "NotebookEdit"):
        return False, [], ""

    raw_path = str(tool_input.get("file_path", ""))
    if not raw_path:
        return False, [], ""
    path = Path(raw_path)
    candidates = []
    if path.is_absolute():
        candidates.append(path)
    else:
        cwd = tool_input.get("cwd") or os.getcwd()
        candidates.append(Path(str(cwd)) / path)
        candidates.append(root / path)

    relative_str = ""
    for candidate in candidates:
        try:
            resolved = candidate.resolve()
        except OSError:
            continue
        try:
            relative_str = resolved.relative_to(root).as_posix()
            break
        except ValueError:
            continue
    if not relative_str:
        return False, [], ""  # outside the repository
    if relative_str in LOCAL_VALUE_FILES or relative_str in SKIP_FILES:
        return False, [], ""
    # Local-only tooling may legitimately need the real values in order to
    # find and replace them.
    if relative_str.startswith(".claude/scripts/"):
        return False, [], ""

    texts: list[str] = []
    if tool_name == "Write":
        content = tool_input.get("content")
        if isinstance(content, str):
            texts.append(content)
    elif tool_name == "Edit":
        new_string = tool_input.get("new_string")
        if isinstance(new_string, str):
            texts.append(new_string)
    elif tool_name == "MultiEdit":
        for edit in tool_input.get("edits", []) or []:
            if isinstance(edit, dict) and isinstance(edit.get("new_string"), str):
                texts.append(edit["new_string"])
    elif tool_name == "NotebookEdit":
        new_source = tool_input.get("new_source")
        if isinstance(new_source, str):
            texts.append(new_source)

    if not texts:
        return False, [], ""
    return True, texts, relative_str


# ---------------------------------------------------------------------------
# Reporting
# ---------------------------------------------------------------------------


def report(findings: list[Finding]) -> None:
    lines = ["BLOCKED: outbound GitHub payload contains sensitive data.", ""]
    for finding in findings[:10]:
        lines.append(f"  rule : {finding.rule} — {finding.description}")
        lines.append(f"  match: {redact(finding.match)[:MAX_SNIPPET]}")
        if finding.context:
            # The context can contain other sensitive values next to the
            # match — mask the whole thing, not just the matched fragment.
            lines.append(f"  where: {redact(finding.context)[:MAX_SNIPPET]!r}")
        lines.append("")
    if len(findings) > 10:
        lines.append(f"  ... and {len(findings) - 10} more finding(s)")
        lines.append("")
    lines.append("Remediation:")
    lines.append("  - Rewrite the payload using the symbolic tokens from")
    lines.append("    .claude/env-map.example.md (e.g. ${PRIMARY_HOST}, ${NAS_IP},")
    lines.append("    ${DEFAULT_GATEWAY}, ${DATA_ROOT}, ${MONITOR_HOME}).")
    lines.append("  - Use repo-relative paths, never absolute local paths.")
    lines.append("  - For documentation examples use the RFC 5737 ranges")
    lines.append("    192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24.")
    lines.append("  - Never include real media filenames, video titles/IDs, task or")
    lines.append("    media IDs, cookies, tokens, or personal email addresses.")
    lines.append("  - Do not disable this hook; rewrite the content instead.")
    sys.stderr.write("\n".join(lines) + "\n")


# ---------------------------------------------------------------------------
# Entry points
# ---------------------------------------------------------------------------


def run_hook() -> int:
    try:
        payload = json.load(sys.stdin)
    except (json.JSONDecodeError, ValueError):
        print("gh_sanitize_guard: unreadable hook payload", file=sys.stderr)
        return 2

    tool_name = str(payload.get("tool_name", ""))
    tool_input = payload.get("tool_input") or {}
    root = project_dir()

    texts: list[str] = []
    scan_path: str | None = None

    if tool_name == "Bash":
        command = str(tool_input.get("command", ""))
        is_write, payload_texts, files = collect_bash_payloads(command)
        if not is_write:
            return 0
        texts.extend(payload_texts)
        for path_text in files:
            content = _read_text_file(path_text)
            if content:
                texts.append(content)
    elif tool_name.startswith("mcp__github__"):
        texts.extend(collect_mcp_payloads(tool_name, tool_input))
    else:
        is_write, payload_texts, relative = collect_file_payloads(tool_name, tool_input, root)
        if not is_write:
            return 0
        texts.extend(payload_texts)
        scan_path = relative

    if not texts:
        return 0

    if "__UNVERIFIABLE_STDIN_PAYLOAD__" in texts:
        sys.stderr.write(
            "BLOCKED: the GitHub payload is piped on stdin, so it cannot be\n"
            "verified before it leaves the machine.\n"
            "Remediation: write the body to a file and pass it with\n"
            "  gh <group> create --body-file <path>\n"
            "so this gate can read and check it.\n"
        )
        return 2

    if "__UNVERIFIABLE_FILE__" in texts:
        sys.stderr.write(
            "BLOCKED: a file in the GitHub payload could not be read, so its\n"
            "content cannot be verified before it leaves the machine.\n"
            "Remediation: write the body to a file in one step, then create\n"
            "the issue or pull request in a second step with\n"
            "  gh <group> create --body-file <path>\n"
            "A file that is created by the very same command cannot be read\n"
            "yet, so the gate cannot check it.\n"
        )
        return 2

    if "__UNVERIFIABLE_EXPANSION__" in texts:
        sys.stderr.write(
            "BLOCKED: the GitHub payload contains a shell expansion whose\n"
            "value cannot be verified before it leaves the machine.\n"
            "Remediation: pass the literal text. Quote symbolic tokens with\n"
            "single quotes (--body '${PRIMARY_HOST}'), because the shell would\n"
            "otherwise expand them, or read the body from a file with\n"
            "--body-file.\n"
        )
        return 2

    try:
        cfg = load_config(root)
    except ConfigError as exc:
        sys.stderr.write(
            f"BLOCKED: the sanitization gate could not load its configuration.\n"
            f"  {exc}\n"
            "Refusing to let an unverified GitHub write through.\n"
        )
        return 2

    findings: list[Finding] = []
    for text in texts:
        findings.extend(scan_text(cfg, text, path=scan_path))
        # Encoded payloads are decoded and checked as well.
        for decoded in _decoded_variants(text):
            findings.extend(scan_text(cfg, decoded, path=scan_path))

    if findings:
        report(findings)
        return 2
    return 0


def run_scan(root: Path, config_path: Path | None) -> int:
    try:
        cfg = load_config(root, config_path)
    except ConfigError as exc:
        print(f"sanitize-scan: {exc}", file=sys.stderr)
        return 2

    findings: list[Finding] = []
    for path in sorted(root.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(root).as_posix()
        if rel in SKIP_FILES:
            continue
        # Local-only tooling may reference the real values on purpose.
        if rel.startswith(".claude/scripts/"):
            continue
        if any(part in SKIP_DIRS for part in path.relative_to(root).parts[:-1]):
            continue
        if path.suffix.lower() in {
            ".png",
            ".jpg",
            ".jpeg",
            ".gif",
            ".ico",
            ".pdf",
            ".zip",
            ".gz",
            ".woff",
            ".woff2",
        }:
            continue
        try:
            if path.stat().st_size > MAX_FILE_BYTES:
                print(f"sanitize-scan: skipped (too large) {rel}")
                continue
            data = path.read_bytes()
        except OSError:
            continue
        if b"\x00" in data[:4096]:
            continue  # binary
        text = data.decode("utf-8", errors="replace")
        for finding in scan_text(cfg, text, path=rel):
            index = text.find(finding.match)
            line = text.count("\n", 0, index) + 1 if index >= 0 else 0
            findings.append(
                Finding(finding.rule, finding.description, finding.match, f"{rel}:{line}")
            )

    if not findings:
        print("sanitize-scan: no sensitive values found in tracked files.")
        return 0

    print(f"sanitize-scan: {len(findings)} finding(s)\n")
    for finding in findings:
        print(f"  {finding.context}  [{finding.rule}] {finding.description}")
        print(f"      {redact(finding.match)[:MAX_SNIPPET]}")
    print(
        "\nUse symbolic tokens from .claude/env-map.example.md and repo-relative\n"
        "paths. Documentation examples use RFC 5737 ranges."
    )
    return 2


def main(argv: list[str]) -> int:
    if "--scan-path" in argv:
        index = argv.index("--scan-path")
        target = argv[index + 1] if index + 1 < len(argv) else "."
        root = Path(target).resolve()
        if not root.is_dir():
            root = root.parent
        if "--project-dir" in argv:
            project_index = argv.index("--project-dir")
            if project_index + 1 < len(argv):
                root = Path(argv[project_index + 1]).resolve()
        config_path = None
        if "--config" in argv:
            config_index = argv.index("--config")
            if config_index + 1 < len(argv):
                config_path = Path(argv[config_index + 1]).resolve()
        return run_scan(root, config_path)
    return run_hook()


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except SystemExit:
        raise
    except Exception as exc:  # noqa: BLE001 - never fail open
        sys.stderr.write(f"gh_sanitize_guard: unexpected error: {exc!r}\n")
        sys.stderr.write("Refusing to let an unverified GitHub write through.\n")
        sys.exit(2)
