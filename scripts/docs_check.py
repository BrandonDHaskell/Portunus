#!/usr/bin/env python3
"""docs_check.py: fail when the docs drift from the code (task docs:check).

Each check compares a fact the docs state with the code that defines it:

  links    every relative Markdown link and #anchor resolves
  env      every PORTUNUS_* variable the server reads is documented, and
           every PORTUNUS_* name the docs mention exists in the server or
           in Kconfig
  tasks    every `task NAME` the docs cite is defined in Taskfile.yml
  routes   docs/api.md headings match the registered HTTP routes, both ways
  schema   docs/database.md covers every table, column and migration that
           the migrations produce
  reasons  docs/database.md lists every access decision reason the code
           can return

Prose ("the firmware hashes on-device") cannot be checked this way; the PR
checklist covers that. Standard library only, so it runs on a bare CI
runner. Run from anywhere in the checkout.
"""

import pathlib
import re
import sqlite3
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent

# Docs that describe proposals or history: their names need not exist.
# Links in them are still checked.
# A plan leaves this set as its phases ship and its names become real.
NOT_CURRENT = {"docs/iec62443_gap_analysis.md", "docs/grpc_implementation_plan.md",
               "docs/log_archive_plan.md", "docs/member_lifecycle_plan.md",
               # Dated audits of the code before the credential model reset.
               "docs/audit/01_database.md", "docs/audit/02_server.md",
               "docs/audit/03_firmware.md", "docs/audit/04_grpc.md",
               "docs/audit/business_rules.md",
               # Remediation plan: names its phases will add.
               "docs/audit/remediation_plan.md"}


def tracked_markdown():
    out = subprocess.run(["git", "ls-files", "*.md"], cwd=ROOT, check=True,
                         capture_output=True, text=True).stdout.split()
    return [ROOT / p for p in out if not p.startswith(".claude/")]


def rel(path):
    return path.relative_to(ROOT).as_posix()


def read(path):
    return (ROOT / path).read_text(encoding="utf-8")


def strip_fences(text):
    return re.sub(r"```.*?```", "", text, flags=re.S)


def slug(heading):
    """GitHub's anchor for a heading."""
    return re.sub(r"[^a-z0-9 _-]", "", heading.strip().lower()).replace(" ", "-")


def check_links(docs):
    errors = []
    anchors = {}
    for doc in docs:
        text = doc.read_text(encoding="utf-8")
        for link in re.findall(r"\]\(([^)\s]+)\)", strip_fences(text)):
            if re.match(r"[a-z]+:", link):
                continue
            path, _, anchor = link.partition("#")
            target = (doc.parent / path).resolve() if path else doc
            if not target.exists():
                errors.append(f"{rel(doc)}: link to missing file {link}")
                continue
            if anchor and target.suffix == ".md":
                if target not in anchors:
                    body = strip_fences(target.read_text(encoding="utf-8"))
                    anchors[target] = {slug(h) for h in re.findall(r"^#+ (.*)$", body, re.M)}
                if anchor not in anchors[target]:
                    errors.append(f"{rel(doc)}: link to missing anchor {link}")
    return errors


def check_env(docs):
    errors = []
    server = set()
    for f in [*(ROOT / "server/internal/config").glob("*.go"), *(ROOT / "server/cmd").rglob("*.go")]:
        if not f.name.endswith("_test.go"):
            server |= set(re.findall(r'"(PORTUNUS_[A-Z0-9_]+)"', f.read_text(encoding="utf-8")))
    kconfig = set()
    for f in (ROOT / "access_module").rglob("Kconfig*"):
        if not {"build", "managed_components"} & set(f.relative_to(ROOT).parts):
            kconfig |= set(re.findall(r"^\s*(?:menuconfig|config|choice) (PORTUNUS_[A-Z0-9_]+)",
                                      f.read_text(encoding="utf-8"), re.M))
    known = server | kconfig
    mentioned = {}
    prefixes = {}
    for doc in docs:
        # A trailing `_*` or `_<...>` marks a family such as CONFIG_PORTUNUS_DEV_*.
        for name, family in re.findall(r"(?<![A-Z_])(?:CONFIG_)?(PORTUNUS_[A-Z0-9_]*[A-Z0-9])(_?\*|_<)?",
                                       doc.read_text(encoding="utf-8")):
            (prefixes if family else mentioned).setdefault(name, set()).add(rel(doc))
    for name in sorted(server - set(mentioned)):
        errors.append(f"env: the server reads {name} but no doc mentions it")
    for name, where in sorted(mentioned.items()):
        if where - NOT_CURRENT and name not in known:
            errors.append(f"env: {name} is not read by the server or defined in Kconfig ({', '.join(sorted(where - NOT_CURRENT))})")
    for name, where in sorted(prefixes.items()):
        if where - NOT_CURRENT and not any(k.startswith(name + "_") for k in known):
            errors.append(f"env: no server variable or Kconfig symbol starts with {name}_ ({', '.join(sorted(where - NOT_CURRENT))})")
    return errors


def check_tasks(docs):
    defined = set(re.findall(r"^  ([a-z0-9][a-z0-9:_-]*):\s*$", read("Taskfile.yml"), re.M))
    errors = []
    for doc in docs:
        if rel(doc) in NOT_CURRENT:
            continue
        text = doc.read_text(encoding="utf-8")
        # The lookahead skips families such as `task firmware:*`.
        name = r"([a-z][a-z0-9:_-]*[a-z0-9])(?![a-z0-9:_*<-])"
        cited = set(re.findall(r"`task " + name, text))
        for block in re.findall(r"```(?:bash|sh)?\n(.*?)```", text, re.S):
            cited |= set(re.findall(r"^\s*task " + name, block, re.M))
        for name in sorted(cited - defined):
            errors.append(f"{rel(doc)}: cites `task {name}`, which Taskfile.yml does not define")
    return errors


def check_routes():
    routes = set()
    for f in (ROOT / "server/internal/httpapi").glob("*.go"):
        if not f.name.endswith("_test.go"):
            routes |= set(re.findall(r'HandleFunc\("((?:GET|POST|PUT|PATCH|DELETE) /[^"]*)"', f.read_text(encoding="utf-8")))
    api = {r for r in routes if r.split(" ", 1)[1].startswith(("/v1/", "/admin/v1/"))}
    documented = set(re.findall(r"^#{3,4} ((?:GET|POST|PUT|PATCH|DELETE) /\S+)\s*$", read("docs/api.md"), re.M))
    errors = [f"docs/api.md: documents {r}, which is not a registered route" for r in sorted(documented - routes)]
    errors += [f"docs/api.md: route {r} is registered but not documented" for r in sorted(api - documented)]
    return errors


def check_schema():
    migrations = sorted((ROOT / "server/internal/db/migrations").glob("*.sql"))
    db = sqlite3.connect(":memory:")
    for m in migrations:
        db.executescript(m.read_text(encoding="utf-8"))
    doc = read("docs/database.md")
    errors = []
    for (table,) in db.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'"):
        section = re.search(r"^#{2,4} `%s`\s*$(.*?)(?=^#{2,4} |\Z)" % re.escape(table), doc, re.M | re.S)
        if not section:
            errors.append(f"docs/database.md: table {table} has no section")
            continue
        documented = set(re.findall(r"^\| `([a-z_]+)` \|", section.group(1), re.M))
        for (_, column, *_rest) in db.execute(f"PRAGMA table_info({table})"):
            if column not in documented:
                errors.append(f"docs/database.md: column {table}.{column} is not documented")
    for m in migrations:
        if f"`{m.name}`" not in doc:
            errors.append(f"docs/database.md: migration {m.name} is not listed")
    return errors


def check_reasons():
    # Decide takes every reason from decision_reasons.go (the Go test
    # TestDecisionReasons_AreTheOnlyReasons enforces that), so its constants
    # plus member_<state> for each member state that cannot open doors are the
    # full set (MemberState.CanOpenDoors: pending_permission_assignment and
    # active can).
    code = read("server/internal/portunus/service/decision_reasons.go")
    reasons = set(re.findall(r'^\s+Reason\w+\s*=\s*"([a-z_]+)"', code, re.M))
    if "func MemberStateReason" in code:
        states = re.findall(r'MemberState\w+\s+MemberState = "([a-z_]+)"',
                            read("server/internal/portunus/store/member_access_store.go"))
        if len(states) != 5:
            return [f"member_access_store.go: found {len(states)} member states, expected 5; "
                    "update check_reasons for the new states"]
        reasons |= {f"member_{s}" for s in states
                    if s not in ("pending_permission_assignment", "active")}
    errors = []
    if len(reasons) < 10:
        errors.append(f"decision_reasons.go: found only {len(reasons)} reasons; "
                      "update check_reasons for its new layout")
    doc = read("docs/database.md")
    return errors + [f"docs/database.md: access reason {r} is not in the decision reasons table"
                     for r in sorted(reasons) if f"`{r}`" not in doc]


def main():
    docs = tracked_markdown()
    checks = {
        "links": lambda: check_links(docs),
        "env": lambda: check_env(docs),
        "tasks": lambda: check_tasks(docs),
        "routes": check_routes,
        "schema": check_schema,
        "reasons": check_reasons,
    }
    failed = 0
    for name, run in checks.items():
        errors = run()
        print(f"{name:8} {'ok' if not errors else f'{len(errors)} problem(s)'}")
        for e in errors:
            print(f"  {e}")
        failed += len(errors)
    if failed:
        print(f"\ndocs:check found {failed} problem(s): update the docs (or the code) so they agree.")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
